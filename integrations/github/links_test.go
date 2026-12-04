package github

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/andrewmyhre/huddle/integrations"
)

// linkGitHub is GitHub for the link calls: installation 777 holds acme/api
// (id 11, default main) and acme/web (id 12, private, default trunk), and 888
// holds other/x.
type linkGitHub struct {
	srv *httptest.Server
	mu  sync.Mutex
	// extra repositories of installation 777, to exercise paging.
	extra int
	// classic is "protected", "none" or "forbidden"; rules is the count the
	// rules endpoint returns; adminDenied makes a token with administration a 422.
	classic     string
	rules       int
	adminDenied bool
	calls       []string
	mintBodies  []string
	auth        []string
}

func newLinkGitHub(t *testing.T) *linkGitHub {
	f := &linkGitHub{classic: "none"}
	f.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		f.mu.Lock()
		defer f.mu.Unlock()
		f.calls = append(f.calls, r.Method+" "+r.URL.RequestURI())
		f.auth = append(f.auth, r.Header.Get("Authorization"))
		inst := strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer tok-")
		repos := map[string][]string{
			"777": {`{"id":11,"full_name":"Acme/API","private":false,"default_branch":"main"}`, `{"id":12,"full_name":"Acme/Web","private":true,"default_branch":"trunk"}`},
			"888": {`{"id":21,"full_name":"other/x","private":false,"default_branch":"main"}`},
		}
		switch {
		case r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/access_tokens"):
			var b strings.Builder
			buf := make([]byte, 2048)
			for {
				n, err := r.Body.Read(buf)
				b.Write(buf[:n])
				if err != nil {
					break
				}
			}
			f.mintBodies = append(f.mintBodies, b.String())
			id := strings.Split(r.URL.Path, "/")[3]
			var body struct {
				Repositories []string          `json:"repositories"`
				Permissions  map[string]string `json:"permissions"`
			}
			_ = json.Unmarshal([]byte(b.String()), &body)
			if _, admin := body.Permissions["administration"]; admin && f.adminDenied {
				w.WriteHeader(http.StatusUnprocessableEntity)
				fmt.Fprint(w, `{"message":"permission not granted"}`)
				return
			}
			for _, n := range body.Repositories {
				held := false
				for _, rj := range repos[id] {
					held = held || strings.Contains(strings.ToLower(rj), "/"+strings.ToLower(n)+`"`)
				}
				if !held {
					w.WriteHeader(http.StatusUnprocessableEntity)
					fmt.Fprint(w, `{"message":"not accessible"}`)
					return
				}
			}
			w.WriteHeader(http.StatusCreated)
			fmt.Fprintf(w, `{"token":"tok-%s","expires_at":"2030-01-01T00:00:00Z"}`, id)
		case r.URL.Path == "/installation/repositories":
			all := append([]string{}, repos[inst]...)
			if inst == "777" {
				for i := 0; i < f.extra; i++ {
					all = append(all, fmt.Sprintf(`{"id":%d,"full_name":"Acme/extra%d","default_branch":"main"}`, 1000+i, i))
				}
			}
			page := 1
			fmt.Sscanf(r.URL.Query().Get("page"), "%d", &page)
			lo, hi := (page-1)*100, page*100
			if lo > len(all) {
				lo = len(all)
			}
			if hi > len(all) {
				hi = len(all)
			}
			fmt.Fprintf(w, `{"total_count":%d,"repositories":[%s]}`, len(all), strings.Join(all[lo:hi], ","))
		case r.URL.Path == "/repos/acme/api":
			// Public: any token reads it, as on GitHub. Only the narrowed
			// token request keeps another installation out.
			fmt.Fprint(w, repos["777"][0])
		case r.URL.Path == "/repos/acme/web" && inst == "777":
			fmt.Fprint(w, repos["777"][1])
		case strings.HasSuffix(r.URL.Path, "/protection"):
			switch f.classic {
			case "protected":
				fmt.Fprint(w, `{"url":"x"}`)
			case "forbidden":
				w.WriteHeader(http.StatusForbidden)
				fmt.Fprint(w, `{"message":"Resource not accessible by integration"}`)
			default:
				w.WriteHeader(http.StatusNotFound)
				fmt.Fprint(w, `{"message":"Branch not protected"}`)
			}
		case strings.Contains(r.URL.Path, "/rules/branches/"):
			fmt.Fprintf(w, `[%s]`, strings.TrimSuffix(strings.Repeat(`{"type":"pull_request"},`, f.rules), ","))
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(f.srv.Close)
	return f
}

func linker(t *testing.T, f *linkGitHub) (*GitHub, integrations.Host) {
	g := New()
	cfg := globalCfg(t, f.srv.URL)
	g.SetGlobal(func() (integrations.Config, bool) { return cfg, true })
	return g, host{f.srv.Client()}
}

func orgCfg(inst int, login string, suspended bool) integrations.Config {
	return integrations.Config{Public: map[string]any{"installation_id": float64(inst), "account_login": login, "suspended": suspended}}
}

func TestCandidatesAreTheInstallationsRepositories(t *testing.T) {
	f := newLinkGitHub(t)
	f.extra = 130 // 132 in all: two pages
	g, h := linker(t, f)
	rs, err := g.Candidates(context.Background(), h, orgCfg(777, "acme", false), "u")
	if err != nil {
		t.Fatal(err)
	}
	if len(rs) != 132 {
		t.Fatalf("%d candidates, want 132 over two pages", len(rs))
	}
	api := rs[0]
	if api.Kind != "repository" || api.ID != "acme/api" || api.Label != "Acme/API" || api.ExternalID != "11" ||
		api.Attrs["visibility"] != "public" || api.Attrs["default_branch"] != "main" {
		t.Errorf("first candidate = %+v", api)
	}
	if web := rs[1]; web.Attrs["visibility"] != "private" || web.Attrs["default_branch"] != "trunk" {
		t.Errorf("second candidate = %+v", web)
	}
	for _, r := range rs {
		if strings.Contains(r.ID, "other") {
			t.Errorf("another installation's repository offered: %+v", r)
		}
	}
	// The listing token was narrowed to metadata:read and nothing else.
	if len(f.mintBodies) != 1 || !strings.Contains(f.mintBodies[0], `"metadata":"read"`) || strings.Contains(f.mintBodies[0], "contents") {
		t.Errorf("token request = %v", f.mintBodies)
	}
	// Every call went through the host's client to the fake, and none leaked
	// the token into a path.
	for _, c := range f.calls {
		if strings.Contains(c, "tok-") {
			t.Errorf("a token reached a URL: %s", c)
		}
	}
}

func TestCandidatesRefuseNoInstallationAndSuspended(t *testing.T) {
	f := newLinkGitHub(t)
	g, h := linker(t, f)
	for name, cfg := range map[string]integrations.Config{
		"not installed": {Public: map[string]any{}},
		"suspended":     orgCfg(777, "acme", true),
	} {
		_, err := g.Candidates(context.Background(), h, cfg, "u")
		var ref integrations.Refusal
		if !asRefusal(err, &ref) {
			t.Errorf("%s: err = %v, want a Refusal", name, err)
		}
		if err2 := g.Allowed(context.Background(), h, cfg, integrations.Resource{Kind: "repository", ID: "acme/api", ExternalID: "11"}); err2 == nil {
			t.Errorf("%s: Allowed accepted", name)
		}
	}
	if len(f.calls) != 0 {
		t.Errorf("GitHub was called for a refused installation: %v", f.calls)
	}
	// Not configured at all.
	if _, err := New().Candidates(context.Background(), h, orgCfg(777, "acme", false), "u"); err == nil {
		t.Error("an inert App listed repositories")
	}
}

func asRefusal(err error, out *integrations.Refusal) bool {
	r, ok := err.(integrations.Refusal)
	*out = r
	return ok
}

func TestAllowedReverifiesAgainstGitHub(t *testing.T) {
	f := newLinkGitHub(t)
	g, h := linker(t, f)
	ctx := context.Background()
	good := integrations.Resource{Kind: "repository", ID: "acme/api", ExternalID: "11"}
	if err := g.Allowed(ctx, h, orgCfg(777, "acme", false), good); err != nil {
		t.Fatalf("a visible repository was refused: %v", err)
	}
	// The token was narrowed to the one repository.
	if m := f.mintBodies[len(f.mintBodies)-1]; !strings.Contains(m, `"repositories":["api"]`) {
		t.Errorf("link token request = %s", m)
	}
	for name, r := range map[string]integrations.Resource{
		"not in the installation": {Kind: "repository", ID: "acme/secret", ExternalID: "99"},
		"recreated, new id":       {Kind: "repository", ID: "acme/api", ExternalID: "999"},
		"no external id":          {Kind: "repository", ID: "acme/api"},
		"not lowercased":          {Kind: "repository", ID: "Acme/API", ExternalID: "11"},
		"not a repository":        {Kind: "channel", ID: "acme/api", ExternalID: "11"},
		"not owner/name":          {Kind: "repository", ID: "api", ExternalID: "11"},
		"another account":         {Kind: "repository", ID: "other/x", ExternalID: "21"},
	} {
		if err := g.Allowed(ctx, h, orgCfg(777, "acme", false), r); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
	// Cross organization: org B's installation (888) cannot link org A's
	// repository, with the right id and name.
	if err := g.Allowed(ctx, h, orgCfg(888, "other", false), good); err == nil {
		t.Error("org B's installation linked org A's repository")
	}
	// Even naming org B's own account for org A's repository fails: GitHub
	// refuses the narrowed token.
	if err := g.Allowed(ctx, h, orgCfg(888, "acme", false), good); err == nil {
		t.Error("org B's installation, claiming account acme, linked org A's repository")
	}
}

func TestHostWithoutAClientFailsClosed(t *testing.T) {
	f := newLinkGitHub(t)
	g, _ := linker(t, f)
	if _, err := g.Candidates(context.Background(), host{}, orgCfg(777, "acme", false), "u"); err == nil {
		t.Error("listed repositories without a client")
	}
	if len(f.calls) != 0 {
		t.Errorf("reached GitHub without the host's client: %v", f.calls)
	}
}

func TestCheckLinkReportsBranchProtection(t *testing.T) {
	ctx := context.Background()
	r := integrations.Resource{Kind: "repository", ID: "acme/api", ExternalID: "11", Attrs: map[string]string{"default_branch": "main"}}
	for _, c := range []struct {
		name        string
		classic     string
		rules       int
		adminDenied bool
		want        string
	}{
		{"classic protection", "protected", 0, false, CheckProtected},
		{"no protection", "none", 0, false, CheckNotProtected},
		{"a ruleset protects it", "none", 1, false, CheckProtected},
		{"classic unreadable, no ruleset", "forbidden", 0, false, CheckUnknown},
		{"classic unreadable, ruleset", "forbidden", 2, false, CheckProtected},
		{"administration not granted, no ruleset", "none", 0, true, CheckUnknown},
		{"administration not granted, ruleset", "none", 1, true, CheckProtected},
	} {
		f := newLinkGitHub(t)
		f.classic, f.rules, f.adminDenied = c.classic, c.rules, c.adminDenied
		g, h := linker(t, f)
		got, err := g.CheckLink(ctx, h, orgCfg(777, "acme", false), r)
		if err != nil || got.Status != c.want || got.Message == "" {
			t.Errorf("%s: %+v, %v, want %s", c.name, got, err, c.want)
		}
		for _, call := range f.calls {
			if !strings.HasPrefix(call, "GET ") && !strings.HasPrefix(call, "POST /app/installations/") {
				t.Errorf("%s: the check wrote: %s", c.name, call)
			}
		}
	}
	// No default branch: unknown, with no call.
	f := newLinkGitHub(t)
	g, h := linker(t, f)
	if got, _ := g.CheckLink(ctx, h, orgCfg(777, "acme", false), integrations.Resource{Kind: "repository", ID: "acme/api"}); got.Status != CheckUnknown || len(f.calls) != 0 {
		t.Errorf("no branch: %+v calls=%v", got, f.calls)
	}
}

type fakeRenamer struct {
	noLinks
	org  string
	id   int64
	name string
}

func (f *fakeRenamer) RenameRepository(_ context.Context, org string, id int64, name string) (bool, error) {
	f.org, f.id, f.name = org, id, name
	return true, nil
}

func TestRepositoryRenameEventReachesTheRenamer(t *testing.T) {
	g := New()
	fr := &fakeRenamer{}
	g.WithRepositoryLinks(fr)
	ev := func(typ, action, body string) integrations.Event {
		_ = action
		return integrations.Event{Type: typ, Org: "org-1", Payload: []byte(body)}
	}
	if err := g.Handle(context.Background(), host{}, ev("repository", "", `{"action":"renamed","repository":{"id":11,"full_name":"Acme/New-Name"}}`)); err != nil {
		t.Fatal(err)
	}
	if fr.org != "org-1" || fr.id != 11 || fr.name != "acme/new-name" {
		t.Errorf("renamer saw %+v", fr)
	}
	*fr = fakeRenamer{}
	for _, body := range []string{
		`{"action":"edited","repository":{"id":11,"full_name":"a/b"}}`,
		`{"action":"renamed","repository":{"id":0,"full_name":"a/b"}}`,
		`{"action":"renamed","repository":{"id":11,"full_name":"no slash"}}`,
		`{`,
	} {
		if err := g.Handle(context.Background(), host{}, ev("repository", "", body)); err != nil {
			t.Fatal(err)
		}
	}
	if fr.id != 0 {
		t.Errorf("a non-rename or malformed event reached the renamer: %+v", fr)
	}
}

func TestFullNameRefusesDotSegments(t *testing.T) {
	for _, bad := range []string{"./x", "../x", "x/.", "x/..", "./.", "../..", "a/b/c", "a"} {
		if validFullName(bad) {
			t.Errorf("%q accepted", bad)
		}
		if _, ok, _ := normalise("pull_request", []byte(`{"repository":{"full_name":"`+bad+`"}}`)); ok {
			t.Errorf("a webhook for %q was normalised", bad)
		}
	}
	for _, good := range []string{"a/b", "acme/.github", "a.b/c-d_e"} {
		if !validFullName(good) {
			t.Errorf("%q refused", good)
		}
	}
	if _, _, ok := splitRepo("../x"); ok {
		t.Error("splitRepo took ../x")
	}
}

func TestNormaliseCarriesTheRepositoryID(t *testing.T) {
	got, ok, _ := normalise("pull_request", []byte(`{"repository":{"id":42,"full_name":"A/B"},"pull_request":{"number":1}}`))
	if !ok || got[0].RepositoryID != 42 {
		t.Errorf("event = %+v", got)
	}
}

func TestCandidatesSayWhenTheListingIsCut(t *testing.T) {
	f := newLinkGitHub(t)
	f.extra = 2100 // past the 2000 cap
	g, h := linker(t, f)
	rs, cut, err := g.CandidatesTruncated(context.Background(), h, orgCfg(777, "acme", false), "u")
	if err != nil || !cut || len(rs) != 2000 {
		t.Fatalf("%d candidates, truncated=%v, err=%v; want 2000 and truncated", len(rs), cut, err)
	}
	f2 := newLinkGitHub(t)
	f2.extra = 130
	g2, h2 := linker(t, f2)
	if rs, cut, err := g2.CandidatesTruncated(context.Background(), h2, orgCfg(777, "acme", false), "u"); err != nil || cut || len(rs) != 132 {
		t.Errorf("a short listing: %d, truncated=%v, %v", len(rs), cut, err)
	}
}
