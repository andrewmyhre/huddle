package server

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strconv"
	"sync/atomic"
	"testing"
	"time"

	"go.uber.org/zap"
	"go.uber.org/zap/zaptest/observer"

	"github.com/andrewmyhre/huddle/db/sqlc"
)

// propsServer answers /upstream/<model>/props with body and status, and
// counts the requests and the last path and Authorization header.
type propsServer struct {
	*httptest.Server
	hits     atomic.Int32
	path     atomic.Value
	auth     atomic.Value
	status   atomic.Int32
	body     atomic.Value
	delayFor atomic.Int64 // nanoseconds
}

func newPropsServer(t *testing.T, status int, body string) *propsServer {
	t.Helper()
	s := &propsServer{}
	s.status.Store(int32(status))
	s.body.Store(body)
	s.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		s.hits.Add(1)
		s.path.Store(r.URL.EscapedPath())
		s.auth.Store(r.Header.Get("Authorization"))
		if d := time.Duration(s.delayFor.Load()); d > 0 {
			select {
			case <-time.After(d):
			case <-r.Context().Done():
				return
			}
		}
		w.WriteHeader(int(s.status.Load()))
		_, _ = w.Write([]byte(s.body.Load().(string)))
	}))
	t.Cleanup(s.Close)
	return s
}

func propsBody(nCtx int) string {
	return `{"default_generation_settings":{"n_ctx":` + strconv.Itoa(nCtx) + `,"n_predict":-1},"total_slots":3}`
}

func windowPlanner(t *testing.T, srv *propsServer) (*HarnessPlanner, *observer.ObservedLogs) {
	t.Helper()
	core, logs := observer.New(zap.WarnLevel)
	return &HarnessPlanner{log: zap.New(core), propsClient: srv.Client(), providers: &ProviderAPI{}}, logs
}

func windowPlan(kind, base, model string) labPlan {
	return labPlan{
		cfg:      LabConfig{Model: model},
		provider: sqlc.Provider{Name: "llama-swap", Kind: kind, BaseUrl: base},
		env:      map[string]string{"HUDDLE_MODEL": model},
	}
}

// The SDK's headroom, as read from its binary: compact at window - 20000 -
// 13000. These literals are the claim the code comment makes.
func TestLabCompactThresholdArithmetic(t *testing.T) {
	t.Parallel()
	if labSDKOutputReserve != 20000 || labSDKCompactBuffer != 13000 {
		t.Fatalf("reserve %d, buffer %d, want 20000 and 13000", labSDKOutputReserve, labSDKCompactBuffer)
	}
	for _, c := range []struct{ n, want int }{{65024, 32024}, {33001, 1}, {33000, 0}, {32000, -1000}} {
		if got := labCompactThreshold(c.n); got != c.want {
			t.Errorf("labCompactThreshold(%d) = %d, want %d", c.n, got, c.want)
		}
	}
	for _, c := range []struct {
		n    int
		want bool
	}{{65024, true}, {33001, true}, {33000, false}, {32000, false}, {0, false}} {
		if got := labUsableContextWindow(c.n); got != c.want {
			t.Errorf("labUsableContextWindow(%d) = %v, want %v", c.n, got, c.want)
		}
	}
}

func TestLabPropsURL(t *testing.T) {
	t.Parallel()
	for _, c := range []struct{ base, model, want string }{
		{"http://192.168.77.11:9100/v1", "qwen38-27b-general", "http://192.168.77.11:9100/upstream/qwen38-27b-general/props"},
		{"http://192.168.77.11:9100/v1/", "qwen38-27b-general", "http://192.168.77.11:9100/upstream/qwen38-27b-general/props"},
		{"http://ollama:11434", "llama3", "http://ollama:11434/upstream/llama3/props"},
		{"http://h:1/v1", "org/m 1", "http://h:1/upstream/org%2Fm%201/props"},
		{"", "m", ""},
	} {
		if got := labPropsURL(c.base, c.model); got != c.want {
			t.Errorf("labPropsURL(%q, %q) = %q, want %q", c.base, c.model, got, c.want)
		}
	}
}

// The env value per kind: both local kinds get n_ctx unchanged, and an
// Anthropic provider is not asked at all.
func TestWithContextWindowPerKind(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		kind, base string
		want       string
		hits       int32
	}{
		{"openai_compatible", "/v1", "65024", 1},
		{"ollama", "", "65024", 1},
		{"anthropic_api_key", "", "", 0},
	} {
		t.Run(c.kind, func(t *testing.T) {
			t.Parallel()
			srv := newPropsServer(t, http.StatusOK, propsBody(65024))
			l, _ := windowPlanner(t, srv)
			p := l.withContextWindow(context.Background(), windowPlan(c.kind, srv.URL+c.base, "qwen38-27b-general"))
			got, ok := p.env["CLAUDE_CODE_MAX_CONTEXT_TOKENS"]
			if c.want == "" && ok {
				t.Errorf("env set to %q, want unset", got)
			}
			if c.want != "" && got != c.want {
				t.Errorf("CLAUDE_CODE_MAX_CONTEXT_TOKENS = %q, want %q", got, c.want)
			}
			if h := srv.hits.Load(); h != c.hits {
				t.Errorf("props hits = %d, want %d", h, c.hits)
			}
			if c.hits > 0 {
				if path := srv.path.Load(); path != "/upstream/qwen38-27b-general/props" {
					t.Errorf("path = %v", path)
				}
			}
			if _, ok := p.env["CLAUDE_CODE_AUTO_COMPACT_WINDOW"]; ok {
				t.Error("CLAUDE_CODE_AUTO_COMPACT_WINDOW set; its 100k floor cannot express a local window")
			}
		})
	}
}

// Every failure leaves the variable unset and logs a warning naming the
// provider and the model; a window at or below 33000 is refused the same way.
func TestWithContextWindowFallback(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name   string
		status int
		body   string
		delay  time.Duration
		want   string
	}{
		{"usable boundary", http.StatusOK, propsBody(33001), 0, "33001"},
		{"at the floor", http.StatusOK, propsBody(33000), 0, ""},
		{"the issue's 32000", http.StatusOK, propsBody(32000), 0, ""},
		{"no n_ctx", http.StatusOK, `{"total_slots":3}`, 0, ""},
		{"not found", http.StatusNotFound, `{"error":{"message":"model not found"}}`, 0, ""},
		{"error status with a props body", http.StatusServiceUnavailable, propsBody(65024), 0, ""},
		{"not JSON", http.StatusOK, `<html>`, 0, ""},
		{"too slow", http.StatusOK, propsBody(65024), 3 * time.Second, ""},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			srv := newPropsServer(t, c.status, c.body)
			srv.delayFor.Store(int64(c.delay))
			l, logs := windowPlanner(t, srv)
			start := time.Now()
			p := l.withContextWindow(context.Background(), windowPlan("openai_compatible", srv.URL+"/v1", "qwen38-27b-general"))
			if took := time.Since(start); took > labPropsTimeout+500*time.Millisecond*time.Duration(loadFactor) {
				t.Errorf("took %v, want at most about %v", took, labPropsTimeout)
			}
			got, ok := p.env["CLAUDE_CODE_MAX_CONTEXT_TOKENS"]
			if c.want == "" {
				if ok {
					t.Fatalf("env set to %q, want unset", got)
				}
				warns := logs.FilterMessageSnippet("context window not read").All()
				if len(warns) != 1 {
					t.Fatalf("warnings = %d, want 1", len(warns))
				}
				f := warns[0].ContextMap()
				if f["provider"] != "llama-swap" || f["model"] != "qwen38-27b-general" {
					t.Errorf("warning fields = %v", f)
				}
				return
			}
			if got != c.want {
				t.Errorf("CLAUDE_CODE_MAX_CONTEXT_TOKENS = %q, want %q", got, c.want)
			}
			if n := logs.Len(); n != 0 {
				t.Errorf("warnings = %d, want 0", n)
			}
		})
	}
}

// A read is reused within the TTL, refetched after it, and a failure is not
// cached.
func TestWithContextWindowCache(t *testing.T) {
	t.Parallel()
	srv := newPropsServer(t, http.StatusInternalServerError, "")
	l, _ := windowPlanner(t, srv)
	now := time.Date(2026, 11, 26, 12, 0, 0, 0, time.UTC)
	l.now = func() time.Time { return now }
	plan := func() string {
		return l.withContextWindow(context.Background(), windowPlan("openai_compatible", srv.URL+"/v1", "m1")).env["CLAUDE_CODE_MAX_CONTEXT_TOKENS"]
	}
	if got := plan(); got != "" {
		t.Fatalf("on a 500: %q, want unset", got)
	}
	srv.status.Store(http.StatusOK)
	srv.body.Store(propsBody(65024))
	if got := plan(); got != "65024" {
		t.Fatalf("after the 500: %q, want 65024 (a failure must not be cached)", got)
	}
	srv.body.Store(propsBody(40000))
	now = now.Add(labContextWindowTTL - time.Second)
	if got := plan(); got != "65024" {
		t.Errorf("inside the TTL: %q, want the cached 65024", got)
	}
	if h := srv.hits.Load(); h != 2 {
		t.Errorf("hits = %d, want 2", h)
	}
	now = now.Add(time.Second)
	if got := plan(); got != "40000" {
		t.Errorf("at the TTL: %q, want a fresh 40000", got)
	}
	if labContextWindowTTL != 10*time.Minute || labPropsTimeout != 2*time.Second {
		t.Errorf("ttl %v, timeout %v", labContextWindowTTL, labPropsTimeout)
	}
}

// A stored credential is sent as a bearer token; none, no header.
func TestWithContextWindowCredential(t *testing.T) {
	t.Parallel()
	srv := newPropsServer(t, http.StatusOK, propsBody(65024))
	l, _ := windowPlanner(t, srv)
	p := windowPlan("openai_compatible", srv.URL+"/v1", "m")
	p.secret = []byte("sk-local")
	l.withContextWindow(context.Background(), p)
	if got := srv.auth.Load(); got != "Bearer sk-local" {
		t.Errorf("Authorization = %v", got)
	}
	l.withContextWindow(context.Background(), windowPlan("openai_compatible", srv.URL+"/v1", "other"))
	if got := srv.auth.Load(); got != "" {
		t.Errorf("Authorization without a credential = %v", got)
	}
}

// Without a test client the read goes through the provider client, whose
// dialer refuses loopback: the variable stays unset.
func TestWithContextWindowUsesProviderClient(t *testing.T) {
	t.Parallel()
	srv := newPropsServer(t, http.StatusOK, propsBody(65024))
	l, logs := windowPlanner(t, srv)
	l.propsClient = nil
	p := l.withContextWindow(context.Background(), windowPlan("openai_compatible", srv.URL+"/v1", "m"))
	if got, ok := p.env["CLAUDE_CODE_MAX_CONTEXT_TOKENS"]; ok || srv.hits.Load() != 0 || logs.Len() != 1 {
		t.Errorf("env %q, hits %d, warnings %d; want unset, 0, 1", got, srv.hits.Load(), logs.Len())
	}
}

// The session API's launch path is forLaunch, so a session on a local
// provider launches with the window.
func TestSessionLaunchPlanSetsContextWindow(t *testing.T) {
	t.Parallel()
	srv := newPropsServer(t, http.StatusOK, propsBody(65024))
	l, _ := windowPlanner(t, srv)
	a := NewSessionAPI(nil, l, nil)
	p, err := a.launchPlan(context.Background(), windowPlan("openai_compatible", srv.URL+"/v1", "qwen38-27b-general"))
	if err != nil {
		t.Fatal(err)
	}
	if got := p.env["CLAUDE_CODE_MAX_CONTEXT_TOKENS"]; got != "65024" {
		t.Errorf("CLAUDE_CODE_MAX_CONTEXT_TOKENS = %q, want 65024", got)
	}
}

// Past the TTL a failed or timed-out read falls back to the last good window
// for the key, with a warning that says so; a reported window that is too
// small does not, and a newer good read replaces the fallback (F1 of #507's
// review).
func TestWithContextWindowLastKnown(t *testing.T) {
	t.Parallel()
	srv := newPropsServer(t, http.StatusOK, propsBody(65024))
	l, logs := windowPlanner(t, srv)
	now := time.Date(2026, 11, 26, 12, 0, 0, 0, time.UTC)
	l.now = func() time.Time { return now }
	plan := func() (string, bool) {
		v, ok := l.withContextWindow(context.Background(), windowPlan("openai_compatible", srv.URL+"/v1", "qwen38-27b-general")).env["CLAUDE_CODE_MAX_CONTEXT_TOKENS"]
		return v, ok
	}
	lastWarning := func() (string, map[string]interface{}) {
		all := logs.All()
		if len(all) == 0 {
			return "", nil
		}
		return all[len(all)-1].Message, all[len(all)-1].ContextMap()
	}
	if got, _ := plan(); got != "65024" {
		t.Fatalf("first read: %q, want 65024", got)
	}

	now = now.Add(labContextWindowTTL)
	srv.status.Store(http.StatusInternalServerError)
	if got, _ := plan(); got != "65024" {
		t.Errorf("failed read past the TTL: %q, want the last known 65024", got)
	}
	msg, f := lastWarning()
	if msg != "local model context window not read; using last known 65024" || f["provider"] != "llama-swap" || f["model"] != "qwen38-27b-general" {
		t.Errorf("warning = %q %v", msg, f)
	}

	srv.status.Store(http.StatusOK)
	srv.delayFor.Store(int64(3 * time.Second))
	if got, _ := plan(); got != "65024" {
		t.Errorf("timed-out read: %q, want the last known 65024", got)
	}
	srv.delayFor.Store(0)

	srv.body.Store(propsBody(32000))
	if got, ok := plan(); ok {
		t.Errorf("too small a window: %q, want unset rather than the last known", got)
	}
	if msg, _ := lastWarning(); msg != "local model context window not read; the SDK assumes 200k and may not compact in time" {
		t.Errorf("warning = %q", msg)
	}

	srv.body.Store(propsBody(50000))
	if got, _ := plan(); got != "50000" {
		t.Fatalf("good read: %q, want 50000", got)
	}
	now = now.Add(labContextWindowTTL)
	srv.status.Store(http.StatusInternalServerError)
	if got, _ := plan(); got != "50000" {
		t.Errorf("failed read after a newer good one: %q, want 50000", got)
	}
	if h := srv.hits.Load(); h != 6 {
		t.Errorf("hits = %d, want 6", h)
	}
	if n := logs.Len(); n != 4 {
		t.Errorf("warnings = %d, want 4", n)
	}
}
