package main

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"go.uber.org/zap"
	"go.uber.org/zap/zaptest/observer"
)

const brokerTestToken = "0123456789abcdef0123456789abcdef"

// TestFilesBrokerDisabledWithoutURL (IMM-2425): with no broker URL the
// wiring builds no client and says so once at info; settings that load say
// the same, so dev keeps working without the broker.
func TestFilesBrokerDisabledWithoutURL(t *testing.T) {
	w := declared(t, map[string]string{})
	cfg, err := w.set.Load()
	if err != nil {
		t.Fatal(err)
	}
	core, logs := observer.New(zap.InfoLevel)
	f, err := newFilesBroker(cfg, zap.New(core))
	if err != nil || f != nil {
		t.Fatalf("newFilesBroker = %v, %v; want nil and no error", f, err)
	}
	if logs.Len() != 1 || logs.All()[0].Level != zap.InfoLevel || !strings.Contains(logs.All()[0].Message, "disabled") {
		t.Errorf("logs = %v, want one info line saying the broker is disabled", logs.All())
	}
}

// TestFilesBrokerEnabledTalksToTheBroker: with a URL and token the client is
// built from them and sends the bearer token.
func TestFilesBrokerEnabledTalksToTheBroker(t *testing.T) {
	var mu sync.Mutex
	var seen []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		seen = append(seen, r.Method+" "+r.URL.Path+" "+r.Header.Get("Authorization"))
		mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"created":true}`))
	}))
	t.Cleanup(srv.Close)
	w := declared(t, map[string]string{"HUDDLE_FILES_BROKER_URL": srv.URL, "HUDDLE_FILES_TOKEN": brokerTestToken})
	cfg, err := w.set.Load()
	if err != nil {
		t.Fatal(err)
	}
	core, logs := observer.New(zap.InfoLevel)
	f, err := newFilesBroker(cfg, zap.New(core))
	if err != nil || f == nil {
		t.Fatalf("newFilesBroker = %v, %v; want a client", f, err)
	}
	const id = "0a1b2c3d-0000-4000-8000-000000000001"
	if err := f.Remove(context.Background(), id); err != nil {
		t.Fatal(err)
	}
	mu.Lock()
	defer mu.Unlock()
	if len(seen) != 1 || seen[0] != "DELETE /v1/projects/"+id+" Bearer "+brokerTestToken {
		t.Errorf("broker saw %v", seen)
	}
	for _, e := range logs.All() {
		if strings.Contains(e.Message+e.ContextMap()["url"].(string), brokerTestToken) {
			t.Error("the token was logged")
		}
	}
}

// TestFilesBrokerURLWithoutTokenStaysDisabled (IMM-2450): the deploy
// manifests reference the token Secret as optional, so a URL with no token
// must load, build no client and warn, rather than crash the pod or call the
// broker unauthenticated. A short token still refuses to start.
func TestFilesBrokerURLWithoutTokenStaysDisabled(t *testing.T) {
	w := declared(t, map[string]string{"HUDDLE_FILES_BROKER_URL": "http://huddle-files:8081"})
	cfg, err := w.set.Load()
	if err != nil {
		t.Fatalf("Load = %v, want a config with the broker URL and no token", err)
	}
	core, logs := observer.New(zap.InfoLevel)
	f, err := newFilesBroker(cfg, zap.New(core))
	if err != nil || f != nil {
		t.Fatalf("newFilesBroker = %v, %v; want nil and no error", f, err)
	}
	warns := logs.FilterLevelExact(zap.WarnLevel).All()
	if len(warns) != 1 || !strings.Contains(warns[0].Message, "HUDDLE_FILES_TOKEN") {
		t.Errorf("warnings = %v, want one naming HUDDLE_FILES_TOKEN", warns)
	}
	short := declared(t, map[string]string{"HUDDLE_FILES_BROKER_URL": "http://huddle-files:8081", "HUDDLE_FILES_TOKEN": "short"})
	if _, err := short.set.Load(); err == nil || !strings.Contains(err.Error(), "HUDDLE_FILES_TOKEN") {
		t.Errorf("Load with a short token = %v, want a refusal naming HUDDLE_FILES_TOKEN", err)
	}
}

// TestFilesTokenWithoutURLWarns (IMM-2425): a token with no URL leaves the
// broker disabled, which is probably a mistake, so it is warned about.
func TestFilesTokenWithoutURLWarns(t *testing.T) {
	w := declared(t, map[string]string{"HUDDLE_FILES_TOKEN": brokerTestToken})
	cfg, err := w.set.Load()
	if err != nil {
		t.Fatal(err)
	}
	core, logs := observer.New(zap.InfoLevel)
	if f, err := newFilesBroker(cfg, zap.New(core)); f != nil || err != nil {
		t.Fatalf("newFilesBroker = %v, %v", f, err)
	}
	warns := logs.FilterLevelExact(zap.WarnLevel).All()
	if len(warns) != 1 || !strings.Contains(warns[0].Message, "HUDDLE_FILES_TOKEN") {
		t.Errorf("warnings = %v, want one naming HUDDLE_FILES_TOKEN", warns)
	}
	// No token, no warning.
	cfg.FilesToken = ""
	core, logs = observer.New(zap.InfoLevel)
	_, _ = newFilesBroker(cfg, zap.New(core))
	if n := len(logs.FilterLevelExact(zap.WarnLevel).All()); n != 0 {
		t.Errorf("%d warnings without a token", n)
	}
}
