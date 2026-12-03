package main

import (
	"encoding/json"
	"net/http"
	"sort"
	"strings"
	"testing"

	"github.com/andrewmyhre/huddle/server"
)

// TestUsersRouteIsAuthenticated: GET /api/v1/users (IMM-2202) is
// registered as Authenticated, which the guard refuses to every project
// token. Its behaviour, the email rule and the token refusal included, is
// tested in server/users_test.go.
func TestUsersRouteIsAuthenticated(t *testing.T) {
	router, err := newRouter(deps{sessions: sessionsOf{}, authorizer: grantsOnly{}, users: server.NewUserAPI(nil, nil, nil, nil)})
	if err != nil {
		t.Fatal(err)
	}
	for _, r := range router.Routes() {
		if r.OperationID != "list-users" {
			continue
		}
		if r.Method != http.MethodGet || r.Path != "/api/v1/users" || r.Permission != server.Authenticated {
			t.Errorf("list-users = %+v, want GET /api/v1/users Authenticated", r)
		}
		return
	}
	t.Error("list-users is not registered")
}

// TestOnlyMeAndUsersCarryAnEmail is the spec half of "a non-admin never
// receives someone else's email" (IMM-2202; the two invitation routes of
// IMM-2248 join them: they show the invited address to whoever holds
// RoleBindings: Read or Create in the organization, the people who see its
// bindings): across every operation and
// every response, the only schemas with an email property are GET
// /api/v1/me's (the caller's own) and GET /api/v1/users' (decided per
// subject in the handler, tested in server/users_test.go). So no other
// route can return an email to anyone, admin or not, and a new response
// with an email field fails here until its access rule has been thought
// about. A free-form value (an event's payload, typed any) has no
// properties to check; see docs/users.md.
func TestOnlyMeAndUsersCarryAnEmail(t *testing.T) {
	spec, err := openAPISpec()
	if err != nil {
		t.Fatal(err)
	}
	var doc struct {
		Paths      map[string]map[string]json.RawMessage `json:"paths"`
		Components struct {
			Schemas map[string]json.RawMessage `json:"schemas"`
		} `json:"components"`
	}
	if err := json.Unmarshal(spec, &doc); err != nil {
		t.Fatal(err)
	}
	// hasEmail reports whether a schema, or anything it references, has a
	// property whose name contains "email".
	memo := map[string]bool{}
	var hasEmail func(raw json.RawMessage, seen map[string]bool) bool
	hasEmail = func(raw json.RawMessage, seen map[string]bool) bool {
		var v any
		if err := json.Unmarshal(raw, &v); err != nil {
			return false
		}
		var walk func(v any) bool
		walk = func(v any) bool {
			switch x := v.(type) {
			case map[string]any:
				if ref, ok := x["$ref"].(string); ok {
					name := strings.TrimPrefix(ref, "#/components/schemas/")
					if r, done := memo[name]; done {
						return r
					}
					if seen[name] {
						return false
					}
					seen[name] = true
					r := hasEmail(doc.Components.Schemas[name], seen)
					memo[name] = r
					return r
				}
				if props, ok := x["properties"].(map[string]any); ok {
					for k := range props {
						if strings.Contains(strings.ToLower(k), "email") {
							return true
						}
					}
				}
				for _, c := range x {
					if walk(c) {
						return true
					}
				}
			case []any:
				for _, c := range x {
					if walk(c) {
						return true
					}
				}
			}
			return false
		}
		return walk(v)
	}
	var got []string
	for path, ops := range doc.Paths {
		for method, raw := range ops {
			var op struct {
				OperationID string                     `json:"operationId"`
				Responses   map[string]json.RawMessage `json:"responses"`
			}
			if err := json.Unmarshal(raw, &op); err != nil {
				continue
			}
			for _, resp := range op.Responses {
				if hasEmail(resp, map[string]bool{}) {
					got = append(got, op.OperationID)
					break
				}
			}
			_ = path
			_ = method
		}
	}
	// create-my-subscription, list-my-subscriptions and patch-my-subscription
	// (IMM-2956) carry account_email: the email of the Claude account a user
	// signed in with, shown only to that user. It is not a Huddle user email.
	sort.Strings(got)
	// The two subscription login answers (IMM-2961) carry the caller's own
	// Claude account email, as Claude Code reported it for the caller's own
	// subscription: no other user's.
	if strings.Join(got, ",") != "block-user,create-my-subscription,create-organization-invitation,get-me,list-admin-users,list-my-subscriptions,list-organization-invitations,list-users,logout-my-subscription,patch-my-subscription,resend-organization-invitation,submit-my-subscription-login-code,unblock-user" {
		t.Errorf("operations whose responses can carry an email = %v, want only [block-user create-my-subscription create-organization-invitation get-me list-admin-users list-my-subscriptions list-organization-invitations list-users logout-my-subscription patch-my-subscription resend-organization-invitation submit-my-subscription-login-code unblock-user]", got)
	}
}
