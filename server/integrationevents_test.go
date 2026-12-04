package server

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/andrewmyhre/huddle/db/sqlc"
	"github.com/andrewmyhre/huddle/integrations"
)

// The shared inbound webhook route (IMM-2997), over a fake receiver that
// signs like GitHub: HMAC-SHA256 of the body in X-Hub-Signature-256, the
// delivery id in X-GitHub-Delivery, the installation id in the JSON.

const (
	evSecret = "install-level-secret"
	evOrg    = "11111111-1111-1111-1111-111111111111"
)

// evReceiver is a fake integration of kind github. parsed counts bodies it
// JSON-decoded, which it does only after the HMAC passes.
type evReceiver struct {
	mu      sync.Mutex
	parsed  int
	handled []integrations.Event
	failure error
}

func (e *evReceiver) Kind() string                                        { return integrations.KindGitHub }
func (e *evReceiver) Display() integrations.Display                       { return integrations.Display{} }
func (e *evReceiver) Config() integrations.ConfigSchema                   { return integrations.ConfigSchema{} }
func (e *evReceiver) Validate(context.Context, integrations.Config) error { return nil }
func (e *evReceiver) Test(context.Context, integrations.Host, integrations.Config) (integrations.TestResult, error) {
	return integrations.TestResult{}, nil
}
func (e *evReceiver) AuthModel() integrations.AuthModel { return integrations.AuthAppInstall }

func (e *evReceiver) Verify(r *http.Request, body []byte, _ integrations.Config) (integrations.Event, error) {
	mac := hmac.New(sha256.New, []byte(evSecret))
	mac.Write(body)
	want := "sha256=" + hex.EncodeToString(mac.Sum(nil))
	if !hmac.Equal([]byte(want), []byte(r.Header.Get("X-Hub-Signature-256"))) {
		// A populated event beside the error: only the refusal keeps it out.
		return integrations.Event{ReplayKey: r.Header.Get("X-GitHub-Delivery"), ExternalID: "42"}, errors.New("bad signature")
	}
	e.mu.Lock()
	e.parsed++
	e.mu.Unlock()
	var p struct {
		Installation struct {
			ID json.Number `json:"id"`
		} `json:"installation"`
	}
	if err := json.Unmarshal(body, &p); err != nil {
		return integrations.Event{}, err
	}
	return integrations.Event{ReplayKey: r.Header.Get("X-GitHub-Delivery"), ExternalID: p.Installation.ID.String(), Payload: body}, nil
}

func (e *evReceiver) Handle(_ context.Context, _ integrations.Host, ev integrations.Event) error {
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.failure != nil {
		return e.failure
	}
	e.handled = append(e.handled, ev)
	return nil
}

// evStore is an in-memory IntegrationEventStore: installation "42" is bound.
type evStore struct {
	mu       sync.Mutex
	seen     map[string]bool
	lookups  int
	expired  float64
	expireOK int64
}

func (s *evStore) GetGitHubIntegrationByInstallation(_ context.Context, id string) (sqlc.GetGitHubIntegrationByInstallationRow, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.lookups++
	if id != "42" {
		return sqlc.GetGitHubIntegrationByInstallationRow{}, pgx.ErrNoRows
	}
	var u pgtype.UUID
	_ = u.Scan(evOrg)
	return sqlc.GetGitHubIntegrationByInstallationRow{OrganizationID: u}, nil
}
func (s *evStore) GetSlackIntegrationByTeam(context.Context, string) (sqlc.GetSlackIntegrationByTeamRow, error) {
	return sqlc.GetSlackIntegrationByTeamRow{}, pgx.ErrNoRows
}
func (s *evStore) MarkIntegrationEventSeen(_ context.Context, a sqlc.MarkIntegrationEventSeenParams) (int64, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.seen == nil {
		s.seen = map[string]bool{}
	}
	k := a.Kind + "/" + a.DeliveryKey
	if s.seen[k] {
		return 0, nil
	}
	s.seen[k] = true
	return 1, nil
}
func (s *evStore) ForgetIntegrationEvent(_ context.Context, a sqlc.ForgetIntegrationEventParams) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.seen, a.Kind+"/"+a.DeliveryKey)
	return nil
}
func (s *evStore) ExpireIntegrationEventsSeen(_ context.Context, secs float64) (int64, error) {
	s.expired = secs
	return s.expireOK, nil
}

type evRig struct {
	h     http.Handler
	recv  *evReceiver
	store IntegrationEventStore
}

func newEvRig(t *testing.T, store IntegrationEventStore) *evRig {
	t.Helper()
	reg := integrations.NewRegistry()
	recv := &evReceiver{}
	if err := reg.Register(recv); err != nil {
		t.Fatal(err)
	}
	r := NewRouter("t", "0")
	api := NewIntegrationEventsAPI(reg, store, nil, nil)
	if err := RegisterHandler(r, Operation{OperationID: "ev", Method: http.MethodPost, Path: IntegrationEventsPath, Permission: Public}, api.Handler()); err != nil {
		t.Fatal(err)
	}
	return &evRig{h: mustBuild(t, r, bufferLogger(&bytes.Buffer{})), recv: recv, store: store}
}

func sign(body []byte) string {
	mac := hmac.New(sha256.New, []byte(evSecret))
	mac.Write(body)
	return "sha256=" + hex.EncodeToString(mac.Sum(nil))
}

func (g *evRig) post(kind string, body []byte, sig, delivery string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(http.MethodPost, "/integrations/"+kind+"/events", bytes.NewReader(body))
	if sig != "" {
		req.Header.Set("X-Hub-Signature-256", sig)
	}
	req.Header.Set("X-GitHub-Delivery", delivery)
	rec := httptest.NewRecorder()
	g.h.ServeHTTP(rec, req)
	return rec
}

func evBody(install string) []byte { return []byte(`{"installation":{"id":` + install + `}}`) }

func TestIntegrationEventsAcceptsAVerifiedDelivery(t *testing.T) {
	t.Parallel()
	g := newEvRig(t, &evStore{})
	b := evBody("42")
	rec := g.post("github", b, sign(b), "d-1")
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d: %s", rec.Code, rec.Body)
	}
	if len(g.recv.handled) != 1 || g.recv.handled[0].Org != evOrg || g.recv.handled[0].Kind != "github" {
		t.Fatalf("handled = %+v, want one event routed to %s", g.recv.handled, evOrg)
	}
}

// A bad or missing signature returns before the body is parsed or any lookup
// runs: the body is not even JSON, and the receiver never decodes it.
func TestIntegrationEventsSignatureComesFirst(t *testing.T) {
	t.Parallel()
	st := &evStore{}
	g := newEvRig(t, st)
	for name, sig := range map[string]string{"missing": "", "wrong": "sha256=" + strings.Repeat("0", 64)} {
		rec := g.post("github", []byte("{not json"), sig, "d-x")
		if rec.Code != http.StatusUnauthorized {
			t.Errorf("%s signature: status = %d, want 401", name, rec.Code)
		}
	}
	if g.recv.parsed != 0 || st.lookups != 0 || len(st.seen) != 0 || len(g.recv.handled) != 0 {
		t.Errorf("parsed=%d lookups=%d seen=%d handled=%d, want all 0", g.recv.parsed, st.lookups, len(st.seen), len(g.recv.handled))
	}
}

// An installation nobody bound and a forged signature give the same answer
// byte for byte, so the route is no probe for which installations exist.
func TestIntegrationEventsUnknownInstallationLooksLikeABadSignature(t *testing.T) {
	t.Parallel()
	g := newEvRig(t, &evStore{})
	b := evBody("999")
	unknown := g.post("github", b, sign(b), "d-1")
	forged := g.post("github", b, "sha256="+strings.Repeat("0", 64), "d-2")
	if unknown.Code != http.StatusUnauthorized || forged.Code != unknown.Code || forged.Body.String() != unknown.Body.String() {
		t.Fatalf("unknown = %d %q, forged = %d %q, want identical 401s", unknown.Code, unknown.Body, forged.Code, forged.Body)
	}
	if len(g.recv.handled) != 0 {
		t.Error("an event for an unbound installation was handled")
	}
}

func TestIntegrationEventsRefusesAnOversizedBody(t *testing.T) {
	t.Parallel()
	g := newEvRig(t, &evStore{})
	big := append(evBody("42")[:len(evBody("42"))-1:len(evBody("42"))-1], bytes.Repeat([]byte(" "), IntegrationEventMaxBytes)...)
	// Declared length.
	rec := g.post("github", big, sign(big), "d-big")
	if rec.Code != http.StatusRequestEntityTooLarge {
		t.Errorf("declared length: status = %d, want 413", rec.Code)
	}
	// Undeclared length (chunked): the reader's own bound must stop it.
	req := httptest.NewRequest(http.MethodPost, "/integrations/github/events", noLen(big))
	req.ContentLength = -1
	req.Header.Set("X-Hub-Signature-256", sign(big))
	rec2 := httptest.NewRecorder()
	g.h.ServeHTTP(rec2, req)
	if rec2.Code != http.StatusRequestEntityTooLarge {
		t.Errorf("undeclared length: status = %d, want 413", rec2.Code)
	}
	if g.recv.parsed != 0 {
		t.Error("an oversized body reached the receiver")
	}
	// A body at exactly the bound is read.
	ok := append(evBody("42")[:len(evBody("42"))-1:len(evBody("42"))-1], bytes.Repeat([]byte(" "), IntegrationEventMaxBytes-len(evBody("42"))+1)...)
	ok = append(ok[:IntegrationEventMaxBytes-1], '}')
	if len(ok) != IntegrationEventMaxBytes {
		t.Fatalf("fixture is %d bytes", len(ok))
	}
	if rec := g.post("github", ok, sign(ok), "d-edge"); rec.Code != http.StatusOK {
		t.Errorf("body of exactly the bound: status = %d, want 200", rec.Code)
	}
}

// noLen hides the length of b from httptest.NewRequest.
func noLen(b []byte) *noLenReader { return &noLenReader{r: bytes.NewReader(b)} }

type noLenReader struct{ r *bytes.Reader }

func (n *noLenReader) Read(p []byte) (int, error) { return n.r.Read(p) }

func TestIntegrationEventsDropsAReplay(t *testing.T) {
	t.Parallel()
	g := newEvRig(t, &evStore{})
	b := evBody("42")
	for i, want := range []int{200, 200} {
		if rec := g.post("github", b, sign(b), "d-same"); rec.Code != want {
			t.Fatalf("delivery %d: status = %d, want %d", i, rec.Code, want)
		}
	}
	if len(g.recv.handled) != 1 {
		t.Fatalf("handled %d times, want 1", len(g.recv.handled))
	}
	if rec := g.post("github", b, sign(b), "d-other"); rec.Code != 200 || len(g.recv.handled) != 2 {
		t.Errorf("a new delivery id must be handled: status %d, handled %d", rec.Code, len(g.recv.handled))
	}
}

// A handler that fails frees the delivery id, so the provider's redelivery
// runs again and is not swallowed as a replay.
func TestIntegrationEventsFailedHandlerIsRetriable(t *testing.T) {
	t.Parallel()
	g := newEvRig(t, &evStore{})
	b := evBody("42")
	g.recv.failure = errors.New("boom")
	if rec := g.post("github", b, sign(b), "d-1"); rec.Code != http.StatusInternalServerError {
		t.Fatalf("failing handler: status = %d, want 500", rec.Code)
	}
	g.recv.failure = nil
	if rec := g.post("github", b, sign(b), "d-1"); rec.Code != 200 || len(g.recv.handled) != 1 {
		t.Errorf("redelivery: status %d, handled %d, want 200 and 1", rec.Code, len(g.recv.handled))
	}
}

func TestIntegrationEventsUnknownKindIs404(t *testing.T) {
	t.Parallel()
	g := newEvRig(t, &evStore{})
	b := evBody("42")
	for _, k := range []string{"slack", "nonsense"} {
		if rec := g.post(k, b, sign(b), "d"); rec.Code != http.StatusNotFound {
			t.Errorf("kind %q: status = %d, want 404", k, rec.Code)
		}
	}
}

func TestIntegrationEventsSweepUsesTheRetention(t *testing.T) {
	t.Parallel()
	st := &evStore{expireOK: 3}
	NewIntegrationEventsAPI(nil, st, nil, nil).sweepOnce(context.Background())
	if st.expired != 7*24*3600 {
		t.Errorf("retention = %v seconds, want 7 days", st.expired)
	}
}
