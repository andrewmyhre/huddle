package huddle

import (
	"encoding/json"
	"github.com/andrewmyhre/huddle/egress"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
)

// The public agent docs (IMM-2806) are served without sign-in from the UI's
// nginx under /docs/, built into the image from a curated set. These tests pin
// the set, the audit that keeps internals out of it, and the serving config.

type publicDocsManifest struct {
	Title    string   `json:"title"`
	Summary  string   `json:"summary"`
	Sections []string `json:"sections"`
	Pages    []struct {
		Slug        string `json:"slug"`
		Section     string `json:"section"`
		Title       string `json:"title"`
		Description string `json:"description"`
		Source      string `json:"source"`
	} `json:"pages"`
}

func loadPublicDocsManifest(t *testing.T) publicDocsManifest {
	t.Helper()
	var m publicDocsManifest
	if err := json.Unmarshal([]byte(readFile(t, "docs/public/manifest.json")), &m); err != nil {
		t.Fatal(err)
	}
	return m
}

// TestPublicDocsManifestIsTheCuratedSet pins what may be published: only the
// overview, the client docs and the agent pages, every one of them present,
// and every client doc and agent page listed (a new one must be a decision).
func TestPublicDocsManifestIsTheCuratedSet(t *testing.T) {
	m := loadPublicDocsManifest(t)
	if len(m.Pages) == 0 || m.Title == "" || m.Summary == "" {
		t.Fatal("docs/public/manifest.json has no title, summary or pages")
	}
	sources := map[string]bool{}
	slugs := map[string]bool{}
	for _, p := range m.Pages {
		if p.Title == "" || p.Description == "" {
			t.Errorf("page %q needs a title and a description (llms.txt shows both)", p.Slug)
		}
		if !slices.Contains(m.Sections, p.Section) {
			t.Errorf("page %q has unknown section %q", p.Slug, p.Section)
		}
		if sources[p.Source] || slugs[p.Slug] {
			t.Errorf("page %q or its source %q is listed twice", p.Slug, p.Source)
		}
		sources[p.Source], slugs[p.Slug] = true, true
		if !regexp.MustCompile(`^[a-z0-9]+(/[a-z0-9-]+)?$|^[a-z0-9-]+(/[a-z0-9-]+)*$`).MatchString(p.Slug) {
			t.Errorf("slug %q is not a plain path", p.Slug)
		}
		allowed := strings.HasPrefix(p.Source, "docs/public/") || p.Source == "client/README.md" ||
			strings.HasPrefix(p.Source, "client/docs/") || strings.HasPrefix(p.Source, "agentdocs/pages/")
		if !allowed || strings.Contains(p.Source, "..") {
			t.Errorf("page %q: source %q is outside the curated set", p.Slug, p.Source)
		}
		if _, err := os.Stat(p.Source); err != nil {
			t.Errorf("page %q: %v", p.Slug, err)
		}
	}
	for _, glob := range []string{"client/docs/*.md", "agentdocs/pages/llms/*.md"} {
		files, err := filepath.Glob(glob)
		if err != nil || len(files) == 0 {
			t.Fatalf("%s matched nothing (%v): has it moved?", glob, err)
		}
		for _, f := range files {
			// breaking-changes.md is migration notes for internal vendors, almost
			// all of it issue ids that the build strips; not published.
			if !sources[f] && f != "client/docs/breaking-changes.md" {
				t.Errorf("%s is not in docs/public/manifest.json: list it, or say here why not", f)
			}
		}
	}
	for _, f := range []string{"docs/public/overview.md", "client/README.md", "agentdocs/pages/llms.txt"} {
		if !sources[f] {
			t.Errorf("%s must be published", f)
		}
	}
}

// docsAudit is what a published page must never contain. The deployment-derived
// parts are read from deploy/ so a renamed secret or a rotated admin subject
// is covered without editing this test.
type docsAudit struct {
	patterns map[string]*regexp.Regexp
	literals map[string]string
}

var (
	privateIPv4 = regexp.MustCompile(`(?:^|[^0-9.])(?:10\.\d{1,3}\.\d{1,3}\.\d{1,3}|192\.168\.\d{1,3}\.\d{1,3}|172\.(?:1[6-9]|2\d|3[01])\.\d{1,3}\.\d{1,3})(?:$|[^0-9])`)
	clusterDNS  = regexp.MustCompile(`\.svc(?:\.cluster\.local)?\b|\.cluster\.local\b`)
	tokenShapes = regexp.MustCompile(`ghp_[A-Za-z0-9]{20,}|github_pat_[A-Za-z0-9_]{20,}|sk-ant-[A-Za-z0-9_-]{10,}|xox[abp]-[A-Za-z0-9-]{10,}|AKIA[0-9A-Z]{16}|eyJ[A-Za-z0-9_-]{15,}\.[A-Za-z0-9_-]{10,}|-----BEGIN [A-Z ]*PRIVATE KEY-----`)
)

func deployYAML(t *testing.T) map[string]string {
	t.Helper()
	out := map[string]string{}
	err := filepath.WalkDir("deploy", func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if !d.IsDir() && strings.HasSuffix(p, ".yaml") && !strings.HasPrefix(p, "deploy/test-services") {
			b, err := os.ReadFile(p)
			if err != nil {
				return err
			}
			out[p] = string(b)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	// IMM-3126: the manifests are rendered by the charts now, so the audit
	// reads what they render (with the deploy fixture) beside the sealed
	// secrets that stay under deploy/.
	for _, env := range []string{"dev", "prod"} {
		for _, f := range chartFileNames(env) {
			out["charts:"+env+"/"+f] = mustChartManifest(t, env+"/"+f)
		}
	}
	if len(out) < 40 {
		t.Fatalf("read %d deploy manifests, expected many: has deploy/ moved?", len(out))
	}
	return out
}

func newDocsAudit(t *testing.T) docsAudit {
	t.Helper()
	a := docsAudit{
		patterns: map[string]*regexp.Regexp{"a private IPv4 address": privateIPv4, "a cluster-internal DNS name": clusterDNS, "a token or key shape": tokenShapes},
		literals: map[string]string{},
	}
	secretDoc := regexp.MustCompile(`(?m)^kind: (?:SealedSecret|Secret)\s*$`)
	metaName := regexp.MustCompile(`(?m)^  name: ([A-Za-z0-9.-]+)\s*$`)
	nsRef := regexp.MustCompile(`(?m)^\s*namespace: (huddle[a-z0-9-]*)\s*$`)
	hostRef := regexp.MustCompile(`(?m)^\s*- host: ([a-z0-9.-]+)\s*$`)
	adminSub := regexp.MustCompile(`name: HUDDLE_ADMIN_SUB[,\s]+value: "?(\d+)"?`)
	for p, y := range deployYAML(t) {
		for _, doc := range strings.Split(y, "\n---") {
			if secretDoc.MatchString(doc) {
				if m := metaName.FindStringSubmatch(doc); m != nil {
					a.literals["secret name "+m[1]] = m[1]
				}
			}
		}
		for _, m := range nsRef.FindAllStringSubmatch(y, -1) {
			a.literals["namespace "+m[1]] = m[1]
		}
		for _, m := range hostRef.FindAllStringSubmatch(y, -1) {
			a.literals["host "+m[1]] = m[1]
		}
		for _, m := range adminSub.FindAllStringSubmatch(y, -1) {
			a.literals["the admin subject (from "+p+")"] = m[1]
		}
	}
	// The derivation must have found each kind, or the audit would pass empty.
	for _, want := range []string{"secret name huddle-go-credentials-key", "namespace huddle-go-dev", "namespace huddle-go-agents"} {
		if _, ok := a.literals[want]; !ok {
			t.Fatalf("deploy/ yielded no %q: has it moved, or did the derivation break?", want)
		}
	}
	found := false
	for k := range a.literals {
		if strings.HasPrefix(k, "the admin subject") {
			found = true
		}
	}
	if !found {
		t.Fatal("deploy/ yielded no HUDDLE_ADMIN_SUB value")
	}
	return a
}

// check returns one line per forbidden thing found in text.
func (a docsAudit) check(name, text string) []string {
	var bad []string
	for what, re := range a.patterns {
		if m := re.FindString(text); m != "" {
			bad = append(bad, name+": contains "+what+" "+strings.TrimSpace(m))
		}
	}
	for what, lit := range a.literals {
		if strings.Contains(text, lit) {
			bad = append(bad, name+": contains "+what)
		}
	}
	return bad
}

// publishedDocFiles are the files whose bytes reach an anonymous reader: every
// curated source, the manifest (llms.txt and the index come from it), the
// OpenAPI JSON served beside them, and, when a build has run, the generated
// tree itself.
func publishedDocFiles(t *testing.T) []string {
	t.Helper()
	m := loadPublicDocsManifest(t)
	// ui/openapi.json is not here: the spec is published filtered, and the
	// filter and its audit run in the build (ui/scripts/build-docs.mjs, tested
	// in ui/src/lib/buildDocs.test.ts).
	files := []string{"docs/public/manifest.json", "ui/static/robots.txt"}
	for _, p := range m.Pages {
		files = append(files, p.Source)
	}
	_ = filepath.WalkDir("ui/build/docs", func(p string, d fs.DirEntry, err error) error {
		if err == nil && !d.IsDir() {
			files = append(files, p)
		}
		return nil
	})
	return files
}

// TestPublicDocsAudit is the gate before publishing (IMM-2806): no private
// IP (10/8, 172.16/12, 192.168/16), no .svc.cluster.local, no secret name,
// namespace, ingress host, token shape or admin subject in anything served.
func TestPublicDocsAudit(t *testing.T) {
	a := newDocsAudit(t)
	files := publishedDocFiles(t)
	if len(files) < 19 {
		t.Fatalf("auditing %d files, expected at least 20", len(files))
	}
	for _, f := range files {
		for _, bad := range a.check(f, readFile(t, f)) {
			t.Error(bad)
		}
	}
}

// TestPublicDocsAuditFires is the audit's positive control: each rule must
// catch its own kind of text, in a form a page would plausibly hold, so a
// regexp that silently stopped matching fails here rather than passing every
// page. It also pins that the near misses a page legitimately holds pass.
func TestPublicDocsAuditFires(t *testing.T) {
	a := newDocsAudit(t)
	for _, tc := range []struct{ name, text string }{
		{"10/8", "reach it at 10.96.0.1 inside"},
		{"10/8 range", "the ranges 10.0.0.0/8 are blocked"},
		{"172.16/12", "host 172.20.1.5:8080"},
		{"192.168/16", "http://192.168.77.10:30080"},
		{"line start", "192.168.78.1"},
		{"svc", "huddle-go-api.huddle-go-dev.svc.cluster.local:8080"},
		{"svc short", "http://api.ns.svc:8080"},
		{"token", "export TOKEN=ghp_abcdefghijklmnopqrstuvwxyz0123456789"},
		{"jwt", "Authorization: eyJhbGciOiJIUzI1NiJ9.eyJzdWIiOiIxMjM0NTY3ODkwIn0"},
		{"secret name", "see the huddle-go-credentials-key Secret"},
		{"namespace", "runs in huddle-go-dev"},
		{"host", "https://huddle.immutablesoftware.dev/api"},
	} {
		if len(a.check(tc.name, tc.text)) == 0 {
			t.Errorf("audit missed %s: %q", tc.name, tc.text)
		}
	}
	for adminSubKey, v := range a.literals {
		if strings.HasPrefix(adminSubKey, "the admin subject") && len(a.check("admin", "subject "+v)) == 0 {
			t.Errorf("audit missed the admin subject")
		}
	}
	for _, ok := range []string{
		"203.0.113.10 is a documentation address",
		"version 1.10.0.1 of the client",
		"a 172.32.0.1 address is public",
		"the 192.169.0.1 address is public",
		"ranges are the RFC 1918 ranges",
		"huddle.example.com",
		"the API's /v1/messages endpoint",
	} {
		if bad := a.check("ok", ok); len(bad) != 0 {
			t.Errorf("audit flagged %q: %v", ok, bad)
		}
	}
}

// TestPublicDocsServing pins how the route is served: anonymously, with its own
// strict CSP, a short cache, raw markdown as text, and in the image.
func TestPublicDocsServing(t *testing.T) {
	headers := readFile(t, "deploy/ui-docs-headers.conf")
	m := regexp.MustCompile(`(?m)^add_header Content-Security-Policy "([^"]*)" always;$`).FindStringSubmatch(headers)
	if m == nil {
		t.Fatal("deploy/ui-docs-headers.conf has no Content-Security-Policy line")
	}
	const wantCSP = "default-src 'none'; style-src 'self'; img-src 'self' data:; base-uri 'none'; form-action 'none'; frame-ancestors 'none'"
	if m[1] != wantCSP {
		t.Errorf("docs CSP = %q\nwant      %q", m[1], wantCSP)
	}
	for _, bad := range []string{"unsafe-inline", "unsafe-eval", "*", "script-src", "http:"} {
		if strings.Contains(m[1], bad) {
			t.Errorf("docs CSP contains %q", bad)
		}
	}
	for _, h := range []string{`add_header X-Content-Type-Options "nosniff" always;`, `add_header Referrer-Policy "strict-origin-when-cross-origin" always;`} {
		if !strings.Contains(headers, h) {
			t.Errorf("deploy/ui-docs-headers.conf is missing %q", h)
		}
	}

	conf := readFile(t, "deploy/ui-nginx.conf")
	_, after, ok := strings.Cut(conf, "    location /docs/ {")
	if !ok {
		t.Fatal("deploy/ui-nginx.conf has no `location /docs/`")
	}
	block, _, _ := strings.Cut(after, "\n    }")
	for _, want := range []string{
		"include /etc/nginx/ui-docs-headers.conf;",
		`add_header Cache-Control "public, max-age=300, must-revalidate" always;`,
		"text/markdown md;",
		"charset utf-8;",
		"absolute_redirect off;",
		"try_files $uri $uri/ =404;",
	} {
		if !strings.Contains(block, want) {
			t.Errorf("location /docs/ is missing %q", want)
		}
	}
	if !strings.Contains(conf, "location = /docs {") {
		t.Error("/docs without the slash must redirect to /docs/")
	}
	// The route is anonymous: nothing in this server asks for credentials.
	for _, forbidden := range []string{"auth_request", "auth_basic", "satisfy"} {
		if strings.Contains(conf, forbidden) {
			t.Errorf("ui-nginx.conf uses %s: /docs/ must stay anonymous", forbidden)
		}
	}

	df := readFile(t, "deploy/ui.Dockerfile")
	for _, want := range []string{
		"COPY docs/public /src/docs/public",
		"COPY client/README.md /src/client/README.md",
		"COPY client/docs /src/client/docs",
		"COPY agentdocs/pages /src/agentdocs/pages",
		"RUN node scripts/build-docs.mjs",
		"COPY deploy/ui-docs-headers.conf /etc/nginx/ui-docs-headers.conf",
	} {
		if !strings.Contains(df, want) {
			t.Errorf("deploy/ui.Dockerfile is missing %q", want)
		}
	}
	// .dockerignore drops *.md and docs/, which would leave the build with no sources.
	ignore := strings.Split(readFile(t, ".dockerignore"), "\n")
	if !slices.Contains(ignore, "!docs/public") {
		t.Error(".dockerignore must re-include docs/public (it ignores docs and *.md)")
	}
	if i, j := slices.Index(ignore, "docs"), slices.Index(ignore, "!docs/public"); i < 0 || j < i {
		t.Error("!docs/public must come after docs in .dockerignore: the last matching rule wins")
	}

	robots := readFile(t, "ui/static/robots.txt")
	if !strings.Contains(robots, "Allow: /docs/") {
		t.Error("ui/static/robots.txt must allow /docs/")
	}
}

// TestDocsAuditNamesMatchTheFloor pins the namespace list the build's audit
// forbids (ui/scripts/docs-audit-names.json) to the egress package's hard
// floor, so a namespace added there is forbidden in the published docs too.
func TestDocsAuditNamesMatchTheFloor(t *testing.T) {
	var got struct {
		Floor    []string `json:"floor"`
		Prefixes []string `json:"prefixes"`
		Generic  []string `json:"generic"`
	}
	if err := json.Unmarshal([]byte(readFile(t, "ui/scripts/docs-audit-names.json")), &got); err != nil {
		t.Fatal(err)
	}
	if want := egress.Floor(); !slices.Equal(got.Floor, want) {
		t.Errorf("docs-audit-names.json floor = %v, want egress.Floor() = %v", got.Floor, want)
	}
	var prefixes []string
	for _, p := range egress.FloorPrefixes() {
		prefixes = append(prefixes, strings.TrimSuffix(p, "-"))
	}
	if !slices.Equal(got.Prefixes, prefixes) {
		t.Errorf("docs-audit-names.json prefixes = %v, want %v", got.Prefixes, prefixes)
	}
	for _, g := range got.Generic {
		if !slices.Contains(got.Floor, g) {
			t.Errorf("generic name %q is not in the floor", g)
		}
	}
}
