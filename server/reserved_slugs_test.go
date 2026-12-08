package server

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5/pgtype"

	"github.com/andrewmyhre/huddle/db/sqlc"
)

// TestReservedSlugsCoverTheTopLevelPaths (IMM-2185): every first path
// segment the app itself serves is reserved, read from where it is
// defined rather than from memory, so a new top-level route or ingress
// prefix fails here until it is added to reservedSlugs. The sources:
// the ingress prefixes, the service worker's and the dev proxy's API
// prefixes, the UI's top-level route directories (through route groups),
// and the static directories served at the root. Names a slug cannot have (a dot,
// an underscore, a bracketed SvelteKit parameter) cannot collide and are
// skipped. Each source must yield at least one name, so a moved file
// fails the test rather than passing it empty.
func TestReservedSlugsCoverTheTopLevelPaths(t *testing.T) {
	t.Parallel()
	root := filepath.Join("..")
	found := map[string][]string{}

	// The paths are literal in the chart's template (IMM-3125: the raw
	// deploy/<env>/ingress.yaml is going away), so no helm run is needed.
	ingress, err := os.ReadFile(filepath.Join(root, "charts", "huddle", "templates", "ingress.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	for _, m := range regexp.MustCompile(`path: /([^/,\s}]+)`).FindAllStringSubmatch(string(ingress), -1) {
		found["charts/huddle/templates/ingress.yaml"] = append(found["charts/huddle/templates/ingress.yaml"], m[1])
	}
	// The API's prefixes as the UI knows them: the service worker's
	// bypass list and the dev server's proxy list.
	quoted := regexp.MustCompile(`'/([^'/]+)'`)
	for _, src := range []struct{ file, line string }{
		{filepath.Join("ui", "src", "lib", "sw-policy.ts"), `export const API_PREFIXES = \[[^\]]*\]`},
		{filepath.Join("ui", "vite.config.ts"), `\[[^\]]*\]\.map\(\(p\) => \[p,`},
	} {
		b, err := os.ReadFile(filepath.Join(root, src.file))
		if err != nil {
			t.Fatal(err)
		}
		for _, list := range regexp.MustCompile(src.line).FindAllString(string(b), -1) {
			for _, m := range quoted.FindAllStringSubmatch(list, -1) {
				found[src.file] = append(found[src.file], m[1])
			}
		}
		if len(found[src.file]) == 0 {
			t.Errorf("%s: no prefix list matched %s: has it moved?", src.file, src.line)
		}
	}
	// The UI's top-level routes, through SvelteKit route groups: a
	// "(group)" directory adds no path segment, so its children are
	// top-level too.
	var routes func(dir string)
	routes = func(dir string) {
		entries, err := os.ReadDir(dir)
		if err != nil {
			t.Fatal(err)
		}
		for _, e := range entries {
			if !e.IsDir() {
				continue
			}
			if n := e.Name(); strings.HasPrefix(n, "(") && strings.HasSuffix(n, ")") {
				routes(filepath.Join(dir, n))
			} else {
				found["ui/src/routes"] = append(found["ui/src/routes"], n)
			}
		}
	}
	routes(filepath.Join(root, "ui", "src", "routes"))
	static, err := os.ReadDir(filepath.Join(root, "ui", "static"))
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range static {
		if e.IsDir() {
			found["ui/static"] = append(found["ui/static"], e.Name())
		}
	}
	// The paths the UI's nginx answers itself, such as /docs/ (IMM-2806).
	nginx, err := os.ReadFile(filepath.Join(root, "deploy", "ui-nginx.conf"))
	if err != nil {
		t.Fatal(err)
	}
	for _, m := range regexp.MustCompile(`(?m)^\s*location (?:[=~^]+ )?/([^/\s{]+)`).FindAllStringSubmatch(string(nginx), -1) {
		found["deploy/ui-nginx.conf"] = append(found["deploy/ui-nginx.conf"], m[1])
	}
	for source, names := range found {
		var slugs []string
		for _, n := range names {
			if isProjectSlug(n) {
				slugs = append(slugs, n)
			}
		}
		if len(slugs) == 0 {
			t.Errorf("%s yielded no slug-shaped path (%v): has it moved?", source, names)
		}
		for _, s := range slugs {
			if !reservedSlugs[s] {
				t.Errorf("/%s is a top-level path (%s) but %q is not in reservedSlugs", s, source, s)
			}
		}
	}
	for _, want := range []string{"api", "auth", "health", "lab", "orgs", "projects", "providers", "icons", "admin", "me", "account", "docs"} {
		if !reservedSlugs[want] {
			t.Errorf("%q is not reserved", want)
		}
	}
}

// TestReservedSlugsAreRefusedOnCreate: a project create and an
// organization create, through their routes, refuse each reserved slug
// with 422 naming it, and still take a near miss.
func TestReservedSlugsAreRefusedOnCreate(t *testing.T) {
	t.Parallel()
	orig := newOrgRig(t)
	for s := range reservedSlugs {
		body := `{"slug":"` + s + `","name":"x"}`
		for _, c := range []struct {
			route string
			do    func() *httptest.ResponseRecorder
		}{
			{"POST /api/v1/orgs", func() *httptest.ResponseRecorder {
				return orig.do(t, orgSubAdmin, http.MethodPost, OrganizationsPath, body)
			}},
		} {
			rec := c.do()
			if rec.Code != http.StatusUnprocessableEntity || !strings.Contains(rec.Body.String(), `slug \"`+s+`\" is reserved`) {
				t.Errorf("%s with slug %q = %d %s, want 422 naming it reserved", c.route, s, rec.Code, rec.Body)
			}
		}
	}
	for s := range reservedSlugs {
		if err := checkSlug(s); err == nil {
			t.Errorf("checkSlug(%q) passed; it is reserved", s)
		}
	}
	for _, s := range []string{"apis", "lab2", "my-orgs", "accounts", "my-account"} {
		if err := checkSlug(s); err != nil {
			t.Errorf("checkSlug(%q) = %v, want nil", s, err)
		}
	}
}

// TestReservedProjectSlugOverSQL: both project creates, the default
// organization's and another's, refuse a reserved slug (their rig needs the database;
// the organization rig's project route is a stub).
func TestReservedProjectSlugOverSQL(t *testing.T) {
	t.Parallel()
	rig := newProjectRig(t)
	rig.createOrg(t, "acme")
	for s := range reservedSlugs {
		for _, path := range []string{defaultOrgProjectsPath, OrganizationsPath + "/acme/projects"} {
			rec := rig.do(t, subGlobalManager, http.MethodPost, path, `{"slug":"`+s+`","name":"x"}`)
			if rec.Code != http.StatusUnprocessableEntity || !strings.Contains(rec.Body.String(), `slug \"`+s+`\" is reserved`) {
				t.Errorf("POST %s with slug %q = %d %s, want 422 naming it reserved", path, s, rec.Code, rec.Body)
			}
		}
	}
}

// slugStore is an OrganizationSlugs over fixed rows.
type slugStore struct {
	orgs     []sqlc.Organization
	projects []sqlc.Project
}

func (s slugStore) GetOrganizationBySlug(context.Context, string) (sqlc.Organization, error) {
	return sqlc.Organization{}, nil
}
func (s slugStore) ListOrganizations(context.Context) ([]sqlc.Organization, error) {
	return s.orgs, nil
}
func (s slugStore) ListProjects(context.Context) ([]sqlc.Project, error) { return s.projects, nil }

// TestReservedSlugRows: the startup check names an existing organization
// or project whose slug is reserved, and nothing else.
func TestReservedSlugRows(t *testing.T) {
	t.Parallel()
	id := func(b byte) pgtype.UUID { var u pgtype.UUID; u.Bytes[15] = b; u.Valid = true; return u }
	store := slugStore{
		orgs: []sqlc.Organization{{ID: id(1), Slug: "default"}, {ID: id(2), Slug: "lab"}},
		projects: []sqlc.Project{
			{Slug: "research", OrganizationID: id(1)},
			{Slug: "api", OrganizationID: id(1)},
			{Slug: "ok", OrganizationID: id(2)},
		},
	}
	got, err := ReservedSlugRows(context.Background(), store)
	if err != nil {
		t.Fatal(err)
	}
	if want := []string{"organization lab", "project default/api"}; !slices.Equal(got, want) {
		t.Fatalf("ReservedSlugRows = %v, want %v", got, want)
	}
}
