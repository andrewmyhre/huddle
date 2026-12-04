package server

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"crypto/x509"
	"encoding/hex"
	"encoding/pem"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/andrewmyhre/huddle/integrations"
	"github.com/andrewmyhre/huddle/integrations/github"
)

// The GitHub webhook (IMM-2982) through the real shared route, the real github
// integration and the in-memory delivery store of integrationevents_test.go.

const ghHookSecret = "a-webhook-secret-of-16+"

type ghLinks map[string][]string

func (l ghLinks) ProjectsForRepository(_ context.Context, _, repo string, _ int64) ([]string, error) {
	return l[repo], nil
}

type ghSink struct {
	mu  sync.Mutex
	got []github.RepoEvent
}

func (s *ghSink) RecordRepoEvent(_ context.Context, e github.RepoEvent) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.got = append(s.got, e)
	return nil
}

type ghInst struct {
	mu                   sync.Mutex
	cleared, suspendFlag []string
}

func (i *ghInst) ClearInstallation(_ context.Context, org, inst string) (bool, error) {
	i.mu.Lock()
	defer i.mu.Unlock()
	i.cleared = append(i.cleared, org+"/"+inst)
	return true, nil
}

func (i *ghInst) SetSuspended(_ context.Context, org, inst string, s bool) (bool, error) {
	i.mu.Lock()
	defer i.mu.Unlock()
	i.suspendFlag = append(i.suspendFlag, org+"/"+inst+"/"+map[bool]string{true: "on", false: "off"}[s])
	return true, nil
}

type ghRig struct {
	h     http.Handler
	sink  *ghSink
	inst  *ghInst
	store *evStore
}

func newGHRig(t *testing.T, links ghLinks) *ghRig {
	t.Helper()
	k, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	pemKey := string(pem.EncodeToMemory(&pem.Block{Type: "RSA PRIVATE KEY", Bytes: x509.MarshalPKCS1PrivateKey(k)}))
	cfg := integrations.Config{Public: map[string]any{"app_id": "1", "app_slug": "huddle"}, Secrets: map[string]string{"private_key": pemKey, "webhook_secret": ghHookSecret}}
	sink, inst := &ghSink{}, &ghInst{}
	gh := github.New().WithRepositoryLinks(links).WithEventSink(sink).WithInstallations(inst)
	gh.SetGlobal(func() (integrations.Config, bool) { return cfg, true })
	reg := integrations.NewRegistry()
	if err := reg.Register(gh); err != nil {
		t.Fatal(err)
	}
	store := &evStore{}
	r := NewRouter("t", "0")
	api := NewIntegrationEventsAPI(reg, store, nil, nil)
	if err := RegisterHandler(r, Operation{OperationID: "ev", Method: http.MethodPost, Path: IntegrationEventsPath, Permission: Public}, api.Handler()); err != nil {
		t.Fatal(err)
	}
	return &ghRig{h: mustBuild(t, r, bufferLogger(&bytes.Buffer{})), sink: sink, inst: inst, store: store}
}

func ghSign(body []byte) string {
	mac := hmac.New(sha256.New, []byte(ghHookSecret))
	mac.Write(body)
	return "sha256=" + hex.EncodeToString(mac.Sum(nil))
}

func (g *ghRig) post(event, delivery string, body []byte, sig string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(http.MethodPost, "/integrations/github/events", bytes.NewReader(body))
	if sig != "" {
		req.Header.Set("X-Hub-Signature-256", sig)
	}
	req.Header.Set("X-GitHub-Delivery", delivery)
	req.Header.Set("X-GitHub-Event", event)
	rec := httptest.NewRecorder()
	g.h.ServeHTTP(rec, req)
	return rec
}

const prBody = `{
 "action": "opened",
 "installation": {"id": 42},
 "repository": {"full_name": "Acme/Widgets"},
 "pull_request": {"number": 7, "state": "open", "merged": false, "title": "SECRET TITLE", "head": {"ref": "feat/x", "sha": "abc123"}}
}`

// A wrong or missing signature is refused before the body is read: the body
// is not JSON, so any parse would error, and no lookup or claim happens.
func TestGitHubWebhookSignatureBeforeAnyParse(t *testing.T) {
	t.Parallel()
	g := newGHRig(t, nil)
	garbage := []byte("{\"installation\": {\"id\": 42} ")
	for name, sig := range map[string]string{
		"missing":   "",
		"wrong":     "sha256=" + strings.Repeat("0", 64),
		"malformed": "sha256=zz",
		"no prefix": strings.Repeat("0", 64),
		"sha1":      "sha1=" + strings.Repeat("0", 40),
	} {
		if rec := g.post("pull_request", "d-"+name, garbage, sig); rec.Code != http.StatusUnauthorized {
			t.Errorf("%s: status %d, want 401", name, rec.Code)
		}
	}
	// A well-formed body for a bound installation with a wrong signature must
	// not be routed either (it would parse and route if the check were skipped).
	good := []byte(prBody)
	if rec := g.post("pull_request", "d-forged", good, "sha256="+strings.Repeat("0", 64)); rec.Code != http.StatusUnauthorized {
		t.Errorf("forged signature on a valid body: status %d, want 401", rec.Code)
	}
	if g.store.lookups != 0 || len(g.store.seen) != 0 {
		t.Errorf("lookups=%d claims=%d: an unverified body reached routing", g.store.lookups, len(g.store.seen))
	}
}

// The HMAC covers the raw bytes: the same JSON re-encoded (whitespace) under
// the original signature fails.
func TestGitHubWebhookSignatureIsOverTheRawBytes(t *testing.T) {
	t.Parallel()
	g := newGHRig(t, ghLinks{"acme/widgets": {"p1"}})
	b := []byte(prBody)
	sig := ghSign(b)
	reencoded := []byte(strings.ReplaceAll(prBody, "\n ", " "))
	if bytes.Equal(b, reencoded) {
		t.Fatal("test body was not re-encoded")
	}
	if rec := g.post("pull_request", "d-re", reencoded, sig); rec.Code != http.StatusUnauthorized {
		t.Fatalf("re-encoded body: status %d, want 401", rec.Code)
	}
	if rec := g.post("pull_request", "d-raw", b, sig); rec.Code != http.StatusOK {
		t.Fatalf("raw body: status %d, want 200", rec.Code)
	}
}

func TestGitHubWebhookPingIs200WithoutRouting(t *testing.T) {
	t.Parallel()
	g := newGHRig(t, nil)
	b := []byte(`{"zen":"Keep it logically awesome.","hook_id":1}`)
	if rec := g.post("ping", "d-ping", b, ghSign(b)); rec.Code != http.StatusOK {
		t.Fatalf("ping: status %d, want 200", rec.Code)
	}
	if g.store.lookups != 0 || len(g.store.seen) != 0 {
		t.Error("a ping was routed or claimed")
	}
	// An unsigned ping is still refused.
	if rec := g.post("ping", "d-ping2", b, ""); rec.Code != http.StatusUnauthorized {
		t.Errorf("unsigned ping: status %d, want 401", rec.Code)
	}
}

func TestGitHubWebhookRecordsLinkedRepositoryOnceAndDropsUnlinked(t *testing.T) {
	t.Parallel()
	g := newGHRig(t, ghLinks{"acme/widgets": {"proj-1", "proj-2"}})
	b := []byte(prBody)
	for i := 0; i < 2; i++ {
		if rec := g.post("pull_request", "d-pr", b, ghSign(b)); rec.Code != http.StatusOK {
			t.Fatalf("delivery %d: status %d", i, rec.Code)
		}
	}
	if len(g.sink.got) != 2 {
		t.Fatalf("recorded %d events for a replayed delivery to 2 projects, want 2 (once per project)", len(g.sink.got))
	}
	e := g.sink.got[0]
	want := github.RepoEvent{OrganizationID: evOrg, ProjectID: "proj-1", Delivery: "d-pr", Type: "pull_request", Action: "opened",
		Repository: "acme/widgets", PRNumber: 7, HeadBranch: "feat/x", HeadSHA: "abc123", State: "open"}
	if e != want {
		t.Errorf("event = %+v, want %+v", e, want)
	}
	// A repository no project links is dropped.
	other := []byte(strings.ReplaceAll(prBody, "Acme/Widgets", "acme/other"))
	before := len(g.sink.got)
	if rec := g.post("pull_request", "d-other", other, ghSign(other)); rec.Code != http.StatusOK || len(g.sink.got) != before {
		t.Errorf("unlinked repository: status %d, recorded %d more", rec.Code, len(g.sink.got)-before)
	}
}

func TestGitHubWebhookUnknownInstallationIsDropped(t *testing.T) {
	t.Parallel()
	g := newGHRig(t, ghLinks{"acme/widgets": {"p"}})
	b := []byte(strings.ReplaceAll(prBody, `"id": 42`, `"id": 999`))
	rec := g.post("pull_request", "d-unk", b, ghSign(b))
	// The shared route answers an unbound installation as it does a forged
	// signature (ADR 0004 section 4.1), so GitHub sees a refusal, not a 200.
	if rec.Code != http.StatusUnauthorized || len(g.sink.got) != 0 {
		t.Errorf("status %d, recorded %d, want 401 and none", rec.Code, len(g.sink.got))
	}
}

func TestGitHubWebhookInstallationEvents(t *testing.T) {
	t.Parallel()
	g := newGHRig(t, nil)
	for i, c := range []struct{ action, want string }{{"deleted", "cleared"}, {"suspend", "on"}, {"unsuspend", "off"}} {
		b := []byte(`{"action":"` + c.action + `","installation":{"id":42}}`)
		if rec := g.post("installation", "d-inst-"+c.action, b, ghSign(b)); rec.Code != http.StatusOK {
			t.Fatalf("%d %s: status %d", i, c.action, rec.Code)
		}
	}
	if len(g.inst.cleared) != 1 || g.inst.cleared[0] != evOrg+"/42" {
		t.Errorf("cleared = %v, want [%s/42]", g.inst.cleared, evOrg)
	}
	if len(g.inst.suspendFlag) != 2 || g.inst.suspendFlag[0] != evOrg+"/42/on" || g.inst.suspendFlag[1] != evOrg+"/42/off" {
		t.Errorf("suspend = %v", g.inst.suspendFlag)
	}
	// An action the handler does not act on changes nothing.
	b := []byte(`{"action":"created","installation":{"id":42}}`)
	if rec := g.post("installation", "d-created", b, ghSign(b)); rec.Code != http.StatusOK || len(g.inst.cleared) != 1 || len(g.inst.suspendFlag) != 2 {
		t.Errorf("created: status %d, state changed", rec.Code)
	}
}
