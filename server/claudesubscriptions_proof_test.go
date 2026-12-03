package server

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/danielgtaylor/huma/v2"
	"github.com/google/uuid"
)

// The browser proof of Account > Subscriptions (IMM-2957). TestSubscriptionsProofServer is not a test: unless
// HUDDLE_SUBSCRIPTIONS_PROOF_ADDRFILE is set it skips. When it is set it serves the REAL router with the REAL
// login relay (ClaudeLoginAPI: StartLogin, SubmitLoginCode, CancelLogin, Logout, the one-at-a-time rule, the
// code scrubbing) and /me, with the relay's launcher stubbed at the hub seam by the login tests' fake harness
// (it reports the authorize address, accepts proofGoodCode and refuses any other). The registry routes (list,
// create, rename, default, delete) are the real handlers' wire shapes over an in-memory table, because the real
// registry needs Postgres and Kubernetes volumes (docs/subscriptions.md); it applies the transitions of the
// docs/subscriptions.md table. scripts: ui/scripts/subscriptions-browser.mjs drives headless Chromium against it
// through a proxy and stops it by creating "<addrfile>.stop".
//
// Stand-ins, under paths the real app never uses: /__session (the session cookie to give the browser), /__log
// (what the harness received and what the server logged, to prove the code was relayed once and never logged).

const proofGoodCode = "GOODc0de-abcdef0123456789#GOODstate-0123456789"

// proofRegistry is the in-memory registry: the SubscriptionLoginStore the relay writes through and the table the
// list routes read. One owner at a time is enough for the proof.
type proofRegistry struct {
	mu   sync.Mutex
	subs []*ClaudeSubscription
}

func (r *proofRegistry) find(id string) *ClaudeSubscription {
	for _, s := range r.subs {
		if s.ID == id {
			return s
		}
	}
	return nil
}

func (r *proofRegistry) CheckOwner(_ context.Context, _, id string) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.find(id) == nil {
		return ErrSubscriptionNotFound
	}
	return nil
}

func (r *proofRegistry) update(id string, fn func(*ClaudeSubscription)) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	s := r.find(id)
	if s == nil {
		return ErrSubscriptionNotFound
	}
	fn(s)
	return nil
}

func (r *proofRegistry) MarkLoginStarted(_ context.Context, _, id string) error {
	return r.update(id, func(s *ClaudeSubscription) {
		now := time.Now()
		s.LoginStartedAt, s.LoginErrorAt = &now, nil
		if s.Status != SubscriptionActive {
			s.Status = SubscriptionPendingLogin
		}
	})
}

func (r *proofRegistry) LoginMarker(context.Context, string, string) (LoginMarker, error) {
	return LoginMarker{}, nil
}
func (r *proofRegistry) RestoreLoginMarker(context.Context, string, string, LoginMarker, LoginMarker) error {
	return nil
}

func (r *proofRegistry) MarkActive(_ context.Context, _, id, email, org string) error {
	return r.update(id, func(s *ClaudeSubscription) {
		now := time.Now()
		s.Status, s.LoginStartedAt, s.LoginErrorAt, s.LastLoginAt = SubscriptionActive, nil, nil, &now
		s.AccountEmail, s.AccountOrg = &email, &org
	})
}

func (r *proofRegistry) MarkSignedOut(_ context.Context, _, id string) error {
	return r.update(id, func(s *ClaudeSubscription) {
		s.Status, s.LoginStartedAt, s.LoginErrorAt, s.AccountEmail, s.AccountOrg = SubscriptionSignedOut, nil, nil, nil, nil
	})
}

func (r *proofRegistry) MarkError(_ context.Context, _, id, _ string) error {
	return r.update(id, func(s *ClaudeSubscription) {
		now := time.Now()
		s.LoginStartedAt, s.LoginErrorAt = nil, &now
		if s.Status != SubscriptionActive {
			s.Status = SubscriptionError
		}
	})
}

func (r *proofRegistry) list(_ context.Context, _ *struct{}) (*ListClaudeSubscriptionsOutput, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	out := &ListClaudeSubscriptionsOutput{}
	out.Body.Subscriptions = []ClaudeSubscription{}
	for _, s := range r.subs {
		out.Body.Subscriptions = append(out.Body.Subscriptions, *s)
	}
	return out, nil
}

func (r *proofRegistry) create(_ context.Context, in *CreateClaudeSubscriptionInput) (*ClaudeSubscriptionOutput, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	name := in.Body.Name
	if name != nil && strings.TrimSpace(*name) == "" {
		name = nil
	}
	for _, s := range r.subs {
		if name != nil && s.Name != nil && strings.EqualFold(*s.Name, *name) {
			return nil, huma.Error409Conflict("you already have a subscription with that name")
		}
	}
	s := &ClaudeSubscription{ID: uuid.NewString(), Name: name, Status: SubscriptionPendingLogin, IsDefault: len(r.subs) == 0, CreatedAt: time.Now()}
	r.subs = append(r.subs, s)
	out := &ClaudeSubscriptionOutput{}
	out.Body.Subscription = *s
	return out, nil
}

func (r *proofRegistry) patch(_ context.Context, in *PatchClaudeSubscriptionInput) (*ClaudeSubscriptionOutput, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	s := r.find(in.SubscriptionID)
	if s == nil {
		return nil, errNoSuchSubscription()
	}
	if in.Body.Name != nil {
		if strings.TrimSpace(*in.Body.Name) == "" {
			s.Name = nil
		} else {
			n := *in.Body.Name
			s.Name = &n
		}
	}
	if in.Body.IsDefault != nil {
		for _, o := range r.subs {
			o.IsDefault = false
		}
		s.IsDefault = *in.Body.IsDefault
	}
	out := &ClaudeSubscriptionOutput{}
	out.Body.Subscription = *s
	return out, nil
}

func (r *proofRegistry) del(_ context.Context, in *ClaudeSubscriptionInput) (*struct{}, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	for i, s := range r.subs {
		if s.ID == in.SubscriptionID {
			r.subs = append(r.subs[:i], r.subs[i+1:]...)
			return &struct{}{}, nil
		}
	}
	return nil, errNoSuchSubscription()
}

func TestSubscriptionsProofServer(t *testing.T) {
	addrFile := os.Getenv("HUDDLE_SUBSCRIPTIONS_PROOF_ADDRFILE")
	if addrFile == "" {
		t.Skip("set HUDDLE_SUBSCRIPTIONS_PROOF_ADDRFILE to serve the browser proof")
	}
	reg := &proofRegistry{}
	logs := &lockedLog{}
	log := bufferLogger(logs)
	launcher := &fakeLoginLauncher{url: clURL, logoutOK: true}
	api := NewClaudeLoginAPI(reg, "registry/huddle-go-harness-claude:proof", log)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	api.Start(ctx, launcher)

	const owner = "300000000000000000001"
	store := newMemStore()
	store.data[sessionFor(owner)] = map[string]string{sessionSub: owner, sessionName: "Ann", sessionEmail: "ann@example.com", sessionAvatar: ""}
	r := NewRouter("t", "0").WithAuth(store, nil).WithLog(log)
	for _, err := range []error{
		Register(r, op(http.MethodGet, MePath, Authenticated), NewMe(nil, nil, nil)),
		Register(r, op(http.MethodGet, MeSubscriptionsPath, Authenticated), reg.list),
		Register(r, Operation{OperationID: "create-my-subscription", Method: http.MethodPost, Path: MeSubscriptionsPath, Permission: Authenticated, DefaultStatus: http.StatusCreated}, reg.create),
		Register(r, op(http.MethodPatch, MeSubscriptionPath, Authenticated), reg.patch),
		Register(r, op(http.MethodDelete, MeSubscriptionPath, Authenticated), reg.del),
		Register(r, op(http.MethodPost, MeSubscriptionLoginPath, Authenticated), api.StartLogin),
		Register(r, op(http.MethodPost, MeSubscriptionLoginCodePath, Authenticated), api.SubmitLoginCode),
		Register(r, op(http.MethodDelete, MeSubscriptionLoginPath, Authenticated), api.CancelLogin),
		Register(r, op(http.MethodPost, MeSubscriptionLogoutPath, Authenticated), api.Logout),
	} {
		if err != nil {
			t.Fatal(err)
		}
	}
	inner := mustBuild(t, r, log)

	mux := http.NewServeMux()
	mux.HandleFunc("/__session", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]string{"name": SessionCookie, "value": sessionFor(owner), "good_code": proofGoodCode})
	})
	mux.HandleFunc("/__log", func(w http.ResponseWriter, _ *http.Request) {
		launcher.mu.Lock()
		var received []string
		var stopped []bool
		for _, h := range launcher.launched {
			h.mu.Lock()
			received = append(received, h.codes...)
			stopped = append(stopped, h.stopped)
			h.mu.Unlock()
		}
		launched := len(launcher.launched)
		launcher.mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{"codes_received": received, "launched": launched, "stopped": stopped, "server_log": logs.String()})
	})
	mux.Handle("/", inner)
	srv := httptest.NewServer(mux)
	defer srv.Close()
	if err := os.WriteFile(addrFile, []byte(srv.URL), 0o600); err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(5 * time.Minute)
	for time.Now().Before(deadline) {
		if _, err := os.Stat(addrFile + ".stop"); err == nil {
			return
		}
		time.Sleep(100 * time.Millisecond)
	}
	t.Fatal("the proof server was never stopped")
}
