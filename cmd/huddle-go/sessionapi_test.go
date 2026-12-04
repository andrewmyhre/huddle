package main

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"

	"github.com/andrewmyhre/huddle/server"
)

// The session routes are registered here, in newRouter, so their
// declared permissions are tested here, through the real router. Their
// behaviour, the permission denials included, is tested in
// server/sessionapi_test.go.

var sessionRoutes = []struct {
	method, path, id string
	perm             server.Permission
}{
	{http.MethodPost, server.ConversationsPath, "create-conversation", server.Permission{Resource: server.AgentConversations, Verb: server.Create}},
	{http.MethodGet, server.ProjectProvidersPath, "list-project-providers", server.Permission{Resource: server.AgentConversations, Verb: server.Create}},
	{http.MethodGet, server.ConversationsPath, "list-conversations", server.Permission{Resource: server.AgentConversations, Verb: server.Read}},
	{http.MethodGet, server.ConversationPath, "get-conversation", server.Permission{Resource: server.AgentConversations, Verb: server.Read}},
	{http.MethodPost, server.ConversationMessagesPath, "send-conversation-message", server.Permission{Resource: server.AgentMessages, Verb: server.Create}},
	{http.MethodGet, server.ConversationEventsPath, "list-conversation-events", server.Permission{Resource: server.AgentMessages, Verb: server.Read}},
	{http.MethodGet, server.ImageProxyPath, "image-proxy", server.Permission{Resource: server.AgentConversations, Verb: server.Read}},
	{http.MethodPost, server.ConversationStopPath, "stop-conversation", server.Permission{Resource: server.AgentMessages, Verb: server.Create}},
	{http.MethodPost, server.ConversationResumePath, "resume-conversation", server.Permission{Resource: server.AgentMessages, Verb: server.Create}},
	{http.MethodPut, server.ConversationModelPath, "change-conversation-model", server.Permission{Resource: server.AgentMessages, Verb: server.Create}},
	{http.MethodPut, server.ConversationImagePath, "change-conversation-image", server.Permission{Resource: server.AgentMessages, Verb: server.Create}},
	{http.MethodGet, server.ConversationGoalPath, "get-conversation-goal", server.Permission{Resource: server.AgentMessages, Verb: server.Read}},
	{http.MethodPut, server.ConversationGoalPath, "set-conversation-goal", server.Permission{Resource: server.AgentMessages, Verb: server.Create}},
	{http.MethodDelete, server.ConversationGoalPath, "clear-conversation-goal", server.Permission{Resource: server.AgentMessages, Verb: server.Create}},
	{http.MethodPost, server.ConversationGoalProposalApprovePath, "approve-conversation-goal-proposal", server.Permission{Resource: server.AgentMessages, Verb: server.Create}},
	{http.MethodPost, server.ConversationGoalProposalRejectPath, "reject-conversation-goal-proposal", server.Permission{Resource: server.AgentMessages, Verb: server.Create}},
	{http.MethodPut, server.ConversationSubscriptionSharePath, "share-conversation-subscription", server.Permission{Resource: server.AgentMessages, Verb: server.Create}},
	{http.MethodDelete, server.ConversationSubscriptionSharePath, "unshare-conversation-subscription", server.Permission{Resource: server.AgentMessages, Verb: server.Create}},
	{http.MethodPost, server.ConversationDismissPath, "dismiss-conversation", server.Permission{Resource: server.AgentMessages, Verb: server.Create}},
	{http.MethodPost, server.ConversationCancelTurnPath, "cancel-conversation-turn", server.Permission{Resource: server.AgentMessages, Verb: server.Create}},
	{http.MethodPost, server.ConversationCompactPath, "compact-conversation", server.Permission{Resource: server.AgentMessages, Verb: server.Create}},
	{http.MethodDelete, server.ConversationPath, "delete-conversation", server.Permission{Resource: server.AgentConversations, Verb: server.Delete}},
	{http.MethodDelete, server.ConversationsPath, "delete-conversations", server.Permission{Resource: server.AgentConversations, Verb: server.Delete}},
	{http.MethodPost, server.ConversationPermissionPath, "answer-permission-prompt", server.Permission{Resource: server.PermissionPrompts, Verb: server.Answer}},
	{http.MethodPost, server.ConversationAlwaysAllowPath, "always-allow-permission-prompt", server.Permission{Resource: server.PermissionRules, Verb: server.Create}},
	{http.MethodPost, server.ProjectPermissionRulesPath, "create-project-permission-rule", server.Permission{Resource: server.PermissionRules, Verb: server.Create}},
	{http.MethodGet, server.ProjectPermissionRulesPath, "list-project-permission-rules", server.Permission{Resource: server.PermissionRules, Verb: server.Read}},
	{http.MethodDelete, server.ProjectPermissionRulePath, "delete-project-permission-rule", server.Permission{Resource: server.PermissionRules, Verb: server.Delete}},
	{http.MethodPut, server.ConversationPermissionModePath, "set-conversation-permission-mode", server.Permission{Resource: server.PermissionPrompts, Verb: server.Answer}},
	{http.MethodGet, server.ProjectPermissionModePath, "get-project-permission-mode", server.Permission{Resource: server.PermissionRules, Verb: server.Read}},
	{http.MethodPut, server.ProjectPermissionModePath, "set-project-permission-mode", server.Permission{Resource: server.PermissionPrompts, Verb: server.Answer}},
	{http.MethodPost, server.ConversationQuestionPath, "answer-agent-question", server.Permission{Resource: server.AgentMessages, Verb: server.Create}},
}

// TestSessionRoutesDeclareProjectScopedPermissions: every session
// route is registered at its path with its permission, checked in the
// project's domain.
func TestSessionRoutesDeclareProjectScopedPermissions(t *testing.T) {
	router, err := newRouter(deps{sessions: sessionsOf{}, authorizer: grantsOnly{}, sessionAPI: server.NewSessionAPI(nil, nil, nil)})
	if err != nil {
		t.Fatal(err)
	}
	got := map[string]server.RouteInfo{}
	for _, r := range router.Routes() {
		got[r.OperationID] = r
	}
	for _, w := range sessionRoutes {
		r, ok := got[w.id]
		if !ok {
			t.Errorf("route %s is not registered", w.id)
			continue
		}
		want := server.InProject(w.perm)
		if r.Method != w.method || r.Path != w.path || r.Permission != want || !server.IsProjectScoped(r.Permission) {
			t.Errorf("route %s = %+v, want %s %s %s in the project", w.id, r, w.method, w.path, w.perm)
		}
	}
}

// TestActivityRouteIsAuthenticated: the Activity listing (IMM-2153) is
// registered at its path as Authenticated (IMM-2251): any signed-in user
// passes the guard, and the handler lists only the projects the caller
// reads sessions in. It is not checked in the global domain any more,
// nor in a project or an organization.
func TestActivityRouteIsAuthenticated(t *testing.T) {
	router, err := newRouter(deps{sessions: sessionsOf{}, authorizer: grantsOnly{}, sessionAPI: server.NewSessionAPI(nil, nil, nil)})
	if err != nil {
		t.Fatal(err)
	}
	want := server.Authenticated
	for _, r := range router.Routes() {
		if r.OperationID != "list-activity" {
			continue
		}
		if r.Method != http.MethodGet || r.Path != server.ActivityPath || r.Permission != want {
			t.Fatalf("list-activity = %+v, want GET %s Authenticated", r, server.ActivityPath)
		}
		return
	}
	t.Fatal("list-activity is not registered")
}

// TestSessionsRoutesMirrorTheConversationRoutes (IMM-2661): every route under
// /conversations has a twin at /sessions with the same method, permission
// and project scope, and nothing else is registered at /sessions.
func TestSessionsRoutesMirrorTheConversationRoutes(t *testing.T) {
	router, err := newRouter(deps{sessions: sessionsOf{}, authorizer: grantsOnly{}, sessionAPI: server.NewSessionAPI(nil, nil, nil)})
	if err != nil {
		t.Fatal(err)
	}
	type key struct{ method, path string }
	byRoute := map[key]server.RouteInfo{}
	for _, r := range router.Routes() {
		byRoute[key{r.Method, r.Path}] = r
	}
	conv, sess := 0, 0
	for k, r := range byRoute {
		switch {
		case k.path == server.ConversationsPath || strings.HasPrefix(k.path, server.ConversationsPath+"/"):
			conv++
			twin, ok := byRoute[key{k.method, server.SessionsPathOf(k.path)}]
			if !ok {
				t.Errorf("%s %s has no /sessions twin", k.method, k.path)
				continue
			}
			if twin.Permission != r.Permission || !server.IsProjectScoped(twin.Permission) {
				t.Errorf("%s %s: twin's permission %+v, want %+v in the project", k.method, k.path, twin.Permission, r.Permission)
			}
		case k.path == server.SessionsPath || strings.HasPrefix(k.path, server.SessionsPath+"/"):
			sess++
		}
	}
	if conv == 0 || conv != sess {
		t.Errorf("%d /conversations routes and %d /sessions routes, want the same number, not none", conv, sess)
	}
}

// TestOpenAPIMarksTheConversationRoutesDeprecated (IMM-2661): the document
// names both families, the old one deprecated and the new one not, with the
// new path parameter and the new JSON key in the new one.
func TestOpenAPIMarksTheConversationRoutesDeprecated(t *testing.T) {
	spec, err := openAPISpec()
	if err != nil {
		t.Fatal(err)
	}
	var doc struct {
		Paths map[string]map[string]struct {
			OperationID string `json:"operationId"`
			Deprecated  bool   `json:"deprecated"`
			Parameters  []struct {
				Name string `json:"name"`
			} `json:"parameters"`
		} `json:"paths"`
	}
	if err := json.Unmarshal(spec, &doc); err != nil {
		t.Fatal(err)
	}
	oldItem, newItem := doc.Paths[server.ConversationPath], doc.Paths[server.SessionPath]
	for _, m := range []string{"get", "patch", "delete"} {
		o, n := oldItem[m], newItem[m]
		if o.OperationID == "" || n.OperationID == "" {
			t.Fatalf("%s: missing in one family (old %q, new %q)", m, o.OperationID, n.OperationID)
		}
		if !o.Deprecated || n.Deprecated {
			t.Errorf("%s: old deprecated=%v new deprecated=%v, want true and false", m, o.Deprecated, n.Deprecated)
		}
		names := map[string]bool{}
		for _, p := range n.Parameters {
			names[p.Name] = true
		}
		if !names["sessionID"] || names["conversationID"] {
			t.Errorf("%s: the /sessions operation's parameters are %v, want sessionID and not conversationID", m, names)
		}
	}
	// Routes that are not under /conversations are not deprecated.
	if doc.Paths[server.ActivityPath]["get"].Deprecated {
		t.Error("GET /activity is marked deprecated")
	}
	if !strings.Contains(string(spec), `"undelivered_sessions"`) || !strings.Contains(string(spec), `"undelivered_conversations"`) {
		t.Error("the document lacks one of undelivered_sessions and undelivered_sessions")
	}
}
