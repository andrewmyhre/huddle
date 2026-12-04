package github

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"reflect"
	"sort"
	"strings"
	"sync"
	"testing"

	"go.uber.org/zap"
	"go.uber.org/zap/zapcore"
	"go.uber.org/zap/zaptest/observer"

	"github.com/andrewmyhre/huddle/integrations"
)

// IMM-3004: the session token is narrowed to exactly the linked repositories
// and the fixed permission set, asserted on the request body the fake sees.

type mintRecorder struct {
	mu     sync.Mutex
	bodies []map[string]any
	status int
	srv    *httptest.Server
}

func newMintRecorder(t *testing.T) *mintRecorder {
	m := &mintRecorder{status: http.StatusCreated}
	m.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		var body map[string]any
		_ = json.Unmarshal(b, &body)
		m.mu.Lock()
		m.bodies = append(m.bodies, body)
		st := m.status
		m.mu.Unlock()
		if !strings.HasSuffix(r.URL.Path, "/access_tokens") {
			http.NotFound(w, r)
			return
		}
		w.WriteHeader(st)
		if st != http.StatusCreated {
			fmt.Fprint(w, `{"message":"nope"}`)
			return
		}
		fmt.Fprint(w, `{"token":"ghs_session","expires_at":"2030-01-01T00:00:00Z"}`)
	}))
	t.Cleanup(m.srv.Close)
	return m
}

func (m *mintRecorder) github(t *testing.T) (*GitHub, integrations.Host) {
	g := New()
	cfg := globalCfg(t, m.srv.URL)
	g.SetGlobal(func() (integrations.Config, bool) { return cfg, true })
	return g, host{m.srv.Client()}
}

func (m *mintRecorder) count() int {
	m.mu.Lock()
	defer m.mu.Unlock()
	return len(m.bodies)
}

// Kills: widening the token to the installation's repositories (the body has
// no repository_ids), adding a permission such as workflows, dropping a
// repository id (assertion on the exact body).
func TestSessionTokenIsNarrowedToTheLinkedRepositories(t *testing.T) {
	m := newMintRecorder(t)
	g, h := m.github(t)
	tok, err := g.SessionToken(context.Background(), h, orgCfg(777, "acme", false),
		[]SessionRepo{{FullName: "acme/web", ExternalID: "12"}, {FullName: "acme/api", ExternalID: "11"}})
	if err != nil || tok.Reveal() != "ghs_session" {
		t.Fatalf("token = %v, %v", tok, err)
	}
	if m.count() != 1 {
		t.Fatalf("%d mints, want 1", m.count())
	}
	b := m.bodies[0]
	ids, _ := b["repository_ids"].([]any)
	if len(ids) == 0 {
		t.Fatalf("no repository_ids in the mint body (an unnarrowed token): %v", b)
	}
	var got []int
	for _, v := range ids {
		got = append(got, int(v.(float64)))
	}
	sort.Ints(got)
	if !reflect.DeepEqual(got, []int{11, 12}) {
		t.Errorf("repository_ids = %v, want [11 12]", got)
	}
	if _, has := b["repositories"]; has {
		t.Errorf("a name list was sent beside the ids: %v", b)
	}
	want := map[string]any{"contents": "write", "pull_requests": "write", "metadata": "read"}
	if !reflect.DeepEqual(b["permissions"], want) {
		t.Errorf("permissions = %v, want exactly %v", b["permissions"], want)
	}
	if perms, _ := b["permissions"].(map[string]any); perms["workflows"] != nil {
		t.Error("the token asks for workflows")
	}
	if len(b) != 2 {
		t.Errorf("body has keys beyond repository_ids and permissions: %v", b)
	}
}

// A link that stored no numeric id narrows the whole token by name.
func TestSessionTokenFallsBackToNames(t *testing.T) {
	m := newMintRecorder(t)
	g, h := m.github(t)
	if _, err := g.SessionToken(context.Background(), h, orgCfg(777, "acme", false),
		[]SessionRepo{{FullName: "acme/web", ExternalID: "12"}, {FullName: "acme/api"}}); err != nil {
		t.Fatal(err)
	}
	b := m.bodies[0]
	if !reflect.DeepEqual(b["repositories"], []any{"web", "api"}) {
		t.Errorf("repositories = %v, want [web api]", b["repositories"])
	}
	if _, has := b["repository_ids"]; has {
		t.Errorf("ids sent for a partly id-less set: %v", b)
	}
}

// No links, a suspended installation, no installation and an unconfigured App
// mint nothing: an unnarrowed token would reach the whole installation.
func TestSessionTokenRefusesWithoutAScope(t *testing.T) {
	m := newMintRecorder(t)
	g, h := m.github(t)
	repo := []SessionRepo{{FullName: "acme/api", ExternalID: "11"}}
	if _, err := g.SessionToken(context.Background(), h, orgCfg(777, "acme", false), nil); err == nil {
		t.Error("no repositories minted a token")
	}
	if _, err := g.SessionToken(context.Background(), h, orgCfg(777, "acme", true), repo); !errors.Is(err, ErrSuspended) {
		t.Errorf("suspended = %v, want ErrSuspended", err)
	}
	if _, err := g.SessionToken(context.Background(), h, integrations.Config{Public: map[string]any{}}, repo); !errors.Is(err, ErrNotInstalled) {
		t.Errorf("no installation = %v, want ErrNotInstalled", err)
	}
	if _, err := New().SessionToken(context.Background(), h, orgCfg(777, "acme", false), repo); !errors.Is(err, ErrNotInstalled) {
		t.Errorf("no App = %v, want ErrNotInstalled", err)
	}
	if _, err := g.SessionToken(context.Background(), h, orgCfg(777, "acme", false), []SessionRepo{{FullName: "../x"}}); err == nil {
		t.Error("an invalid repository name minted a token")
	}
	if m.count() != 0 {
		t.Errorf("%d mints went out, want none", m.count())
	}
	m.status = http.StatusUnprocessableEntity
	if _, err := g.SessionToken(context.Background(), h, orgCfg(777, "acme", false), repo); err == nil || strings.Contains(err.Error(), "ghs_") {
		t.Errorf("a refused mint = %v", err)
	}
}

// By name only the name half reaches GitHub, so a link whose owner is not the
// installation's account is left out with a warning, and a set with none left
// mints nothing.
// Kills: dropping the owner check (the body would name "evil-lib" too).
func TestSessionTokenByNameSkipsForeignOwners(t *testing.T) {
	m := newMintRecorder(t)
	g, h := m.github(t)
	core, logs := observer.New(zapcore.WarnLevel)
	g.WithLogger(zap.New(core))
	tok, err := g.SessionToken(context.Background(), h, orgCfg(777, "Acme", false),
		[]SessionRepo{{FullName: "acme/api"}, {FullName: "evil/lib"}})
	if err != nil || tok.Reveal() == "" {
		t.Fatalf("mint = %v, %v", tok, err)
	}
	if !reflect.DeepEqual(m.bodies[0]["repositories"], []any{"api"}) {
		t.Errorf("repositories = %v, want only [api]", m.bodies[0]["repositories"])
	}
	if logs.FilterMessageSnippet("left out of the session token").Len() != 1 {
		t.Errorf("warnings = %v", logs.All())
	}
	if _, err := g.SessionToken(context.Background(), h, orgCfg(777, "acme", false), []SessionRepo{{FullName: "evil/lib"}}); err == nil || m.count() != 1 {
		t.Errorf("a set with no repository of the account minted (%v, %d mints)", err, m.count())
	}
}
