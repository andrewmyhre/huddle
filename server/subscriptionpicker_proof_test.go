package server

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgtype"
)

// The browser proof of the subscription picker (IMM-2959). TestSubscriptionPickerProofServer is not a test: unless
// HUDDLE_PICKER_PROOF_ADDRFILE is set it skips. When it is set it serves the REAL session API (create, list,
// providers and the planner's subscription branch, over the session tests' in-memory store and fake launcher) with
// small stand-ins for what the page also reads (/me, the organizations, the project list and its images) and an
// in-memory /me/settings that moves the same flag the choices read. The launch is a fake: it records the planned pod
// env, which /__launches serves so the script checks it server-side. ui/scripts/subscription-picker-browser.mjs drives
// headless Chromium at 390px against it and stops it by creating "<addrfile>.stop". /__session hands out the cookie.

func TestSubscriptionPickerProofServer(t *testing.T) {
	addrFile := os.Getenv("HUDDLE_PICKER_PROOF_ADDRFILE")
	if addrFile == "" {
		t.Skip("set HUDDLE_PICKER_PROOF_ADDRFILE to serve the browser proof")
	}
	rig, _ := newSubRig(t)
	rig.withSubscriptions(nil,
		subRow(t, subMine, testSub, "work", SubscriptionActive, true),
		subRow(t, subOther, "someone-else", "theirs", SubscriptionActive, true),
	)
	const orgID = "0a0a0a0a-0000-4000-8000-0000000000a1"
	stamp := time.Now().UTC().Format(time.RFC3339)
	project := map[string]any{"id": rig.project, "slug": "p0", "name": "P0", "organization_id": orgID, "organization_slug": "acme", "allowed_providers": nil, "default": nil, "created_at": stamp, "updated_at": stamp}
	settings := func() map[string]any {
		rig.db.mu.Lock()
		defer rig.db.mu.Unlock()
		return map[string]any{"display": map[string]bool{"messages": true, "thoughts": true, "tool_uses": true, "hooks": false, "timestamps": false}, "theme": "system", "palette": "zinc", "launch_on_subscription": rig.db.userSubDefault[testSub], "updated_at": nil}
	}
	reply := func(w http.ResponseWriter, v any) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(v)
	}

	mux := http.NewServeMux()
	mux.HandleFunc("/__session", func(w http.ResponseWriter, _ *http.Request) {
		reply(w, map[string]string{"name": SessionCookie, "value": testSessionID, "project": rig.project})
	})
	mux.HandleFunc("/__launches", func(w http.ResponseWriter, _ *http.Request) {
		var out []map[string]any
		for _, l := range rig.launcher.all() {
			out = append(out, map[string]any{"env": l.spec.Env, "subscription_id": l.spec.SubscriptionID, "provider_egress": l.spec.ProviderEgress})
		}
		reply(w, out)
	})
	mux.HandleFunc("/api/v1/me", func(w http.ResponseWriter, _ *http.Request) {
		reply(w, map[string]any{"id": testSub, "name": "Ann", "email": "ann@example.com", "avatar": "", "roles": []map[string]string{{"domain": rig.project, "role": "Contributor"}}, "multiple_organizations": false})
	})
	mux.HandleFunc("/api/v1/me/personal-organization", func(w http.ResponseWriter, _ *http.Request) {
		reply(w, map[string]any{"id": orgID, "slug": "acme", "name": "Acme", "created_at": stamp, "updated_at": stamp, "personal": true, "created_by": testSub})
	})
	mux.HandleFunc("/api/v1/orgs", func(w http.ResponseWriter, _ *http.Request) {
		reply(w, map[string]any{"organizations": []map[string]any{{"id": orgID, "slug": "acme", "name": "Acme", "created_at": stamp, "updated_at": stamp, "personal": true, "created_by": testSub}}})
	})
	mux.HandleFunc("/api/v1/projects", func(w http.ResponseWriter, _ *http.Request) {
		reply(w, map[string]any{"projects": []any{project}})
	})
	mux.HandleFunc("/api/v1/projects/"+rig.project+"/images", func(w http.ResponseWriter, _ *http.Request) {
		reply(w, map[string]any{"images": []any{}, "default_image_id": ""})
	})
	mux.HandleFunc("/api/v1/me/settings", func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPatch {
			var body struct {
				On *bool `json:"launch_on_subscription"`
			}
			b, _ := io.ReadAll(r.Body)
			_ = json.Unmarshal(b, &body)
			if body.On != nil {
				rig.db.mu.Lock()
				rig.db.userSubDefault = map[string]bool{testSub: *body.On}
				rig.db.mu.Unlock()
			}
		}
		reply(w, settings())
	})
	mux.HandleFunc("/api/v1/me/subscriptions", func(w http.ResponseWriter, _ *http.Request) {
		rig.db.mu.Lock()
		defer rig.db.mu.Unlock()
		var subs []ClaudeSubscription
		for _, r := range rig.db.subRows {
			if r.OwnerUserID == testSub {
				subs = append(subs, ClaudeSubscription{ID: uuidString(r.ID), Name: textPtr(r.Name), Status: r.Status, IsDefault: r.IsDefault, CreatedAt: time.Now()})
			}
		}
		reply(w, map[string]any{"subscriptions": subs})
	})
	mux.Handle("/", rig.h)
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

func textPtr(t pgtype.Text) *string {
	if !t.Valid {
		return nil
	}
	s := strings.Clone(t.String)
	return &s
}
