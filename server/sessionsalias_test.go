package server

import (
	"context"
	"encoding/json"
	"net/http"
	"reflect"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

// IMM-2661: every /conversations route is also served at /sessions, with
// session names in the JSON. The rig registers both families
// (RegisterSessionAliases), so the whole suite already runs the old family
// beside the new one; these tests pin what is different.

// copyTags compares two struct types field by field and tag by tag. A field
// named in differ may carry a different tag (the id, the renamed key); every
// other field must carry the same one, however deep.
func copyTags(t *testing.T, path string, old, cp reflect.Type, differ map[string]bool) {
	t.Helper()
	if old.Kind() != reflect.Struct {
		if old != cp {
			t.Errorf("%s: type %s != %s", path, old, cp)
		}
		return
	}
	if old.NumField() != cp.NumField() {
		t.Errorf("%s: %d fields, copy has %d", path, old.NumField(), cp.NumField())
		return
	}
	for i := 0; i < old.NumField(); i++ {
		a, b := old.Field(i), cp.Field(i)
		p := path + "." + a.Name
		if a.Name != b.Name {
			t.Errorf("%s: copy's field is %s", p, b.Name)
			continue
		}
		if a.Tag != b.Tag && !differ[a.Name] {
			t.Errorf("%s: tag %q, copy's %q", p, a.Tag, b.Tag)
		}
		copyTags(t, p, a.Type, b.Type, differ)
	}
}

// TestSessionsRouteTypesCopyTheirOld: a /sessions input or output is its
// /conversations type with only the id's (or the renamed key's) tag changed.
// Anything else would make the two families answer differently, and the
// old one must stay as it was.
func TestSessionsRouteTypesCopyTheirOld(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name    string
		old, cp any
		differ  []string
	}{
		{"AlwaysAllowInput", AlwaysAllowInput{}, SessionsRouteAlwaysAllowInput{}, []string{"SessionID"}},
		{"AnswerPermissionInput", AnswerPermissionInput{}, SessionsRouteAnswerPermissionInput{}, []string{"SessionID"}},
		{"AnswerQuestionInput", AnswerQuestionInput{}, SessionsRouteAnswerQuestionInput{}, []string{"SessionID"}},
		{"CancelTurnInput", CancelTurnInput{}, SessionsRouteCancelTurnInput{}, []string{"SessionID"}},
		{"CompactSessionInput", CompactSessionInput{}, SessionsRouteCompactSessionInput{}, []string{"SessionID"}},
		{"SessionInput", SessionInput{}, SessionsRouteSessionInput{}, []string{"SessionID"}},
		{"SessionParticipantsInput", SessionParticipantsInput{}, SessionsRouteSessionParticipantsInput{}, []string{"SessionID"}},
		{"SessionPermissionModeInput", SessionPermissionModeInput{}, SessionsRouteSessionPermissionModeInput{}, []string{"SessionID"}},
		{"DismissAgentInput", DismissAgentInput{}, SessionsRouteDismissAgentInput{}, []string{"SessionID"}},
		{"GetSessionInput", GetSessionInput{}, SessionsRouteGetSessionInput{}, []string{"SessionID"}},
		{"InviteParticipantInput", InviteParticipantInput{}, SessionsRouteInviteParticipantInput{}, []string{"SessionID"}},
		{"ListSessionEventsInput", ListSessionEventsInput{}, SessionsRouteListSessionEventsInput{}, []string{"SessionID"}},
		{"MarkConversationReadInput", MarkConversationReadInput{}, SessionsRouteMarkConversationReadInput{}, []string{"SessionID"}},
		{"ProcessNextInput", ProcessNextInput{}, SessionsRouteProcessNextInput{}, []string{"SessionID"}},
		{"RedirectInput", RedirectInput{}, SessionsRouteRedirectInput{}, []string{"SessionID"}},
		{"RemoveParticipantInput", RemoveParticipantInput{}, SessionsRouteRemoveParticipantInput{}, []string{"SessionID"}},
		{"RenameConversationInput", RenameConversationInput{}, SessionsRouteRenameConversationInput{}, []string{"SessionID"}},
		{"SendConversationMessageInput", SendConversationMessageInput{}, SessionsRouteSendConversationMessageInput{}, []string{"SessionID"}},
		{"StreamSessionEventsInput", StreamSessionEventsInput{}, SessionsRouteStreamSessionEventsInput{}, []string{"SessionID"}},
		{"ConversationCreatedOutput", ConversationCreatedOutput{}, SessionsRouteConversationCreatedOutput{}, []string{"Body"}},
		{"ListConversationsOutput", ListConversationsOutput{}, SessionsRouteListConversationsOutput{}, []string{"Body"}},
		{"ConversationOutput", ConversationOutput{}, SessionsRouteConversationOutput{}, []string{"Body"}},
		{"RenameConversationOutput", RenameConversationOutput{}, SessionsRouteRenameConversationOutput{}, []string{"Body"}},
		{"AlwaysAllowOutput", AlwaysAllowOutput{}, SessionsRouteAlwaysAllowOutput{}, []string{"Body"}},
	} {
		differ := map[string]bool{}
		for _, d := range c.differ {
			differ[d] = true
		}
		if len(c.differ) == 1 && c.differ[0] == "Body" {
			// An output differs in one json key of its Body, nothing else.
			old, cp := reflect.TypeOf(c.old), reflect.TypeOf(c.cp)
			ob, _ := old.FieldByName("Body")
			cb, _ := cp.FieldByName("Body")
			diffs := 0
			if ob.Type.NumField() != cb.Type.NumField() {
				t.Errorf("%s.Body has %d fields, the copy's has %d", c.name, ob.Type.NumField(), cb.Type.NumField())
				continue
			}
			for i := 0; i < ob.Type.NumField(); i++ {
				a, b := ob.Type.Field(i), cb.Type.Field(i)
				if a.Name != b.Name || a.Type != b.Type {
					t.Errorf("%s.Body.%s: type or name differs from the copy's %s", c.name, a.Name, b.Name)
				}
				if a.Tag != b.Tag {
					diffs++
					// Only the key of the json tag: the rest of the tag is the same.
					ak, bk := a.Tag.Get("json"), b.Tag.Get("json")
					if strings.TrimPrefix(ak, strings.Split(ak, ",")[0]) != strings.TrimPrefix(bk, strings.Split(bk, ",")[0]) {
						t.Errorf("%s.Body.%s: json options differ: %q vs %q", c.name, a.Name, ak, bk)
					}
					if strings.Replace(string(a.Tag), `json:"`+strings.Split(ak, ",")[0], `json:"`+strings.Split(bk, ",")[0], 1) != string(b.Tag) {
						t.Errorf("%s.Body.%s: tags differ beyond the json key: %q vs %q", c.name, a.Name, a.Tag, b.Tag)
					}
				}
			}
			if diffs != 1 {
				t.Errorf("%s: %d Body fields rename their key, want exactly 1", c.name, diffs)
			}
			// Status and any other top-level field are the same.
			for i := 0; i < old.NumField(); i++ {
				if old.Field(i).Name != "Body" && old.Field(i).Tag != cp.Field(i).Tag {
					t.Errorf("%s.%s: tag differs", c.name, old.Field(i).Name)
				}
			}
			continue
		}
		copyTags(t, c.name, reflect.TypeOf(c.old), reflect.TypeOf(c.cp), differ)
		// The id's tag is the one the family names: sessionID, not conversationID.
		f, _ := reflect.TypeOf(c.cp).FieldByName("SessionID")
		if f.Tag.Get("path") != "sessionID" {
			t.Errorf("%s: id tag %q, want path:\"sessionID\"", c.name, f.Tag)
		}
	}
}

// keysOf reads a JSON object's keys.
func jsonKeys(t *testing.T, body string) map[string]json.RawMessage {
	t.Helper()
	var m map[string]json.RawMessage
	if err := json.Unmarshal([]byte(body), &m); err != nil {
		t.Fatalf("not a JSON object: %v: %s", err, body)
	}
	return m
}

// sameAfterRename: the /sessions body equals the /conversations one with the
// top-level keys in rename (old to new) renamed, byte for byte per value.
func sameAfterRename(t *testing.T, what, oldBody, newBody string, rename map[string]string) {
	t.Helper()
	o, n := jsonKeys(t, oldBody), jsonKeys(t, newBody)
	want := map[string]string{}
	for k, v := range o {
		if nk, ok := rename[k]; ok {
			k = nk
		}
		want[k] = string(v)
	}
	got := map[string]string{}
	for k, v := range n {
		got[k] = string(v)
	}
	if !reflect.DeepEqual(want, got) {
		t.Errorf("%s: /sessions body differs from /conversations with %v renamed:\n old: %s\n new: %s", what, rename, oldBody, newBody)
	}
}

// TestSessionsRoutesServeTheSameAsConversations: the same request on both
// families answers the same status and the same JSON, except the keys the
// session family renames.
func TestSessionsRoutesServeTheSameAsConversations(t *testing.T) {
	t.Parallel()
	rig := newConvAPIRig(t, &sessionPlan{hang: map[int]bool{1: true}})
	rig.api.fileAccess = ProjectFileAccess{Authorizer: rig.authz, Roles: roleTable{}}
	rig.authz.set(grantsIn(rig.project, convCreate, convRead, msgCreate, msgRead, convPatch))
	id, _ := rig.seededSession(t, 2)

	type reply struct {
		code int
		body string
	}
	both := func(method, oldTmpl, body string) (old, nw *reply) {
		t.Helper()
		newTmpl := SessionsPathOf(oldTmpl)
		o := rig.do(t, method, convPath(oldTmpl, rig.project, id), body)
		n := rig.do(t, method, sessionPath(newTmpl, rig.project, id), body)
		return &reply{o.Code, o.Body.String()}, &reply{n.Code, n.Body.String()}
	}

	// GET one: session -> session.
	o, n := both(http.MethodGet, ConversationPath, "")
	if o.code != http.StatusOK || n.code != o.code {
		t.Fatalf("get = %d (sessions) %d (sessions)", o.code, n.code)
	}
	sameAfterRename(t, "get", o.body, n.body, map[string]string{"conversation": "session"})
	if _, ok := jsonKeys(t, n.body)["conversation"]; ok {
		t.Errorf("the /sessions get still says session: %s", n.body)
	}

	// The list: sessions -> sessions.
	o, n = both(http.MethodGet, ConversationsPath, "")
	if o.code != http.StatusOK || n.code != o.code {
		t.Fatalf("list = %d %d", o.code, n.code)
	}
	sameAfterRename(t, "list", o.body, n.body, map[string]string{"conversations": "sessions"})

	// Routes whose JSON names no session answer identically.
	for _, c := range []struct{ method, tmpl, body string }{
		{http.MethodGet, ConversationEventsPath, ""},
		{http.MethodGet, ConversationParticipantsPath, ""},
		{http.MethodPut, ConversationReadPath, `{"seq":1}`},
	} {
		o, n := both(c.method, c.tmpl, c.body)
		if o.code != http.StatusOK || n.code != o.code || o.body != n.body {
			t.Errorf("%s %s: %d %s, /sessions %d %s", c.method, c.tmpl, o.code, o.body, n.code, n.body)
		}
	}

	// A refusal is the same one: an unknown id is 404 on both, with the
	// same problem body.
	unknown := "00000000-0000-4000-8000-000000000001"
	o404 := rig.do(t, http.MethodGet, convPath(ConversationPath, rig.project, unknown), "")
	n404 := rig.do(t, http.MethodGet, sessionPath(SessionPath, rig.project, unknown), "")
	if o404.Code != http.StatusNotFound || n404.Code != o404.Code || o404.Body.String() != n404.Body.String() {
		t.Errorf("unknown id: %d %s vs %d %s", o404.Code, o404.Body, n404.Code, n404.Body)
	}
	// A project the caller has no grant in is refused alike.
	oc := rig.do(t, http.MethodGet, convPath(ConversationPath, rig.other, id), "")
	nc := rig.do(t, http.MethodGet, sessionPath(SessionPath, rig.other, id), "")
	if oc.Code != nc.Code || oc.Code < 400 {
		t.Errorf("another project: %d vs %d, want the same refusal", oc.Code, nc.Code)
	}
	// A bad id answers the same validation error, naming the path parameter
	// of its own family.
	ob := rig.do(t, http.MethodGet, convPath(ConversationPath, rig.project, "nope"), "")
	nb := rig.do(t, http.MethodGet, sessionPath(SessionPath, rig.project, "nope"), "")
	if ob.Code != http.StatusUnprocessableEntity || nb.Code != ob.Code {
		t.Errorf("bad id: %d vs %d, want 422 on both", ob.Code, nb.Code)
	}
	if !strings.Contains(ob.Body.String(), "conversationID") || !strings.Contains(nb.Body.String(), "sessionID") || strings.Contains(nb.Body.String(), "conversationID") {
		t.Errorf("bad id bodies name the wrong parameter:\n old %s\n new %s", ob.Body, nb.Body)
	}
}

// TestSessionsLifecycleSpeaksSession: start, rename, stop and delete through
// /sessions answer session keys, and the old keys are absent.
func TestSessionsLifecycleSpeaksSession(t *testing.T) {
	t.Parallel()
	rig := newConvAPIRig(t, &sessionPlan{hang: map[int]bool{1: true}})
	rig.authz.set(grantsIn(rig.project, convCreate, convRead, msgCreate, msgRead, convPatch, convDelete))
	rec := rig.do(t, http.MethodPost, convPath(SessionsPath, rig.project, ""), createBody(rig.provider, "claude-test", "hi"))
	if rec.Code != http.StatusCreated {
		t.Fatalf("create = %d: %s", rec.Code, rec.Body)
	}
	k := jsonKeys(t, rec.Body.String())
	if _, ok := k["session"]; !ok {
		t.Fatalf("create has no session key: %s", rec.Body)
	}
	if _, ok := k["conversation"]; ok {
		t.Errorf("create still says session: %s", rec.Body)
	}
	var sess Conversation
	if err := json.Unmarshal(k["session"], &sess); err != nil {
		t.Fatal(err)
	}
	if sess.ID == "" || sess.Status != SessionRunning {
		t.Fatalf("session = %+v, want a running one", sess)
	}
	// The session started at /sessions is the one /conversations reads.
	if got := rig.get(t, sess.ID).Body.Conversation.ID; got != sess.ID {
		t.Errorf("/conversations reads %s, want %s", got, sess.ID)
	}

	rec = rig.do(t, http.MethodPatch, sessionPath(SessionPath, rig.project, sess.ID), `{"title":"Renamed"}`)
	if rec.Code != http.StatusOK || jsonKeys(t, rec.Body.String())["session"] == nil || jsonKeys(t, rec.Body.String())["conversation"] != nil {
		t.Errorf("rename = %d %s, want a session key", rec.Code, rec.Body)
	}

	rec = rig.do(t, http.MethodPost, sessionPath(SessionPath+"/stop", rig.project, sess.ID), "")
	if rec.Code != http.StatusOK || jsonKeys(t, rec.Body.String())["session"] == nil || jsonKeys(t, rec.Body.String())["conversation"] != nil {
		t.Errorf("stop = %d %s, want a session key", rec.Code, rec.Body)
	}

	rec = rig.do(t, http.MethodGet, convPath(SessionsPath, rig.project, "")+"?limit=5", "")
	if rec.Code != http.StatusOK || jsonKeys(t, rec.Body.String())["sessions"] == nil || jsonKeys(t, rec.Body.String())["conversations"] != nil {
		t.Errorf("list = %d %s, want a sessions key", rec.Code, rec.Body)
	}

	// The bulk delete answers the same shape on both families.
	o := rig.do(t, http.MethodDelete, convPath(ConversationsPath, rig.project, "")+"?status=stopped&dry_run=true", "")
	n := rig.do(t, http.MethodDelete, convPath(SessionsPath, rig.project, "")+"?status=stopped&dry_run=true", "")
	if o.Code != http.StatusOK || n.Code != o.Code || o.Body.String() != n.Body.String() {
		t.Errorf("bulk delete dry run: %d %s vs %d %s", o.Code, o.Body, n.Code, n.Body)
	}

	rec = rig.do(t, http.MethodDelete, sessionPath(SessionPath, rig.project, sess.ID), "")
	if rec.Code != http.StatusOK && rec.Code != http.StatusNoContent {
		t.Errorf("delete = %d %s", rec.Code, rec.Body)
	}
	if rec := rig.do(t, http.MethodGet, sessionPath(SessionPath, rig.project, sess.ID), ""); rec.Code != http.StatusNotFound {
		t.Errorf("get after delete = %d, want 404", rec.Code)
	}
}

// TestSessionsStreamNamesTheStateFrameSession: the state=true frame that
// carries the row is `event: session` with a `session` key on the /sessions
// stream and `event: session` with a `session` key on the old one;
// stored events are the same on both.
func TestSessionsStreamNamesTheStateFrameSession(t *testing.T) {
	t.Parallel()
	rig := newConvAPIRig(t, &sessionPlan{hang: map[int]bool{1: true}})
	rig.api.streamPoll, rig.api.streamHeartbeat = time.Hour, time.Hour
	rig.api.fileAccess = ProjectFileAccess{Authorizer: rig.authz, Roles: roleTable{}}
	srv := streamServer(t, rig)
	c := rig.create(t, "first")

	s := rig.openStreamAt(t, srv, SessionPath+"/events/stream", rig.project, c.ID, "?state=true", nil)
	if s.resp.StatusCode != http.StatusOK {
		t.Fatalf("the /sessions stream = %d", s.resp.StatusCode)
	}
	frame := s.stateFrame(t, "session", loadFactor*5*time.Second)
	k := jsonKeys(t, frame.data)
	if k["session"] == nil || k["view"] == nil || k["conversation"] != nil {
		t.Errorf("session frame = %s, want {session, view}", frame.data)
	}
	var sess Conversation
	if err := json.Unmarshal(k["session"], &sess); err != nil || sess.ID != c.ID {
		t.Errorf("session frame row = %+v (%v), want %s", sess, err, c.ID)
	}
	for _, name := range []string{"messages", "queue"} {
		s.stateFrame(t, name, loadFactor*5*time.Second)
	}
	s.noStateFrame(t, "conversation", 300*time.Millisecond)

	old := rig.openStream(t, srv, rig.project, c.ID, "?state=true", nil)
	of := old.stateFrame(t, "conversation", loadFactor*5*time.Second)
	if ok := jsonKeys(t, of.data); ok["conversation"] == nil || ok["session"] != nil {
		t.Errorf("session frame = %s, want {session, view}", of.data)
	}
	old.noStateFrame(t, "session", 300*time.Millisecond)
}

// TestSessionsStreamIsReauthorizedOnItsOwnPath: a re-check replays the
// request into the reauth router, which needs a route at the /sessions path
// too, or the stream would end as unauthorized at its first heartbeat. It
// stays open while the grant holds, and ends unauthorized, no retry, when
// the grant is withdrawn.
func TestSessionsStreamIsReauthorizedOnItsOwnPath(t *testing.T) {
	t.Parallel()
	rig := newConvAPIRig(t, nil)
	srv := streamServer(t, rig)
	rig.api.streamHeartbeat = 20 * time.Millisecond
	rig.api.streamPoll = time.Hour
	id, _ := rig.seededSession(t, 1)
	s := rig.openStreamAt(t, srv, SessionPath+"/events/stream", rig.project, id, "", nil)
	s.nextEvent(t, "event 1")
	// Several heartbeats, each a re-check, and no error frame among them.
	beats := 0
	for beats < 5 {
		f := s.next(t, "keep-alive")
		if f.event == "error" {
			t.Fatalf("the stream ended at a re-check: %+v", f)
		}
		if f.comment == "keep-alive" {
			beats++
		}
	}
	rig.authz.set(grantsIn(rig.project, convRead))
	if got := s.expectErrorFrame(t); got != `{"reason":"unauthorized","retry":false}` {
		t.Errorf("error = %s, want unauthorized without retry", got)
	}
}

// TestRegisterSessionAliasesRefusesARouteWithoutATwin: a route added under
// /conversations that no sessionAliases entry names stops startup, so it
// cannot ship without its /sessions twin.
func TestRegisterSessionAliasesRefusesARouteWithoutATwin(t *testing.T) {
	t.Parallel()
	r := NewRouter("t", "0")
	api := &SessionAPI{}
	if err := Register(r, Operation{OperationID: "extra", Method: http.MethodGet, Path: ConversationPath + "/extra", Permission: InProject(convRead)},
		func(ctx context.Context, in *SessionInput) (*struct{}, error) { return nil, nil }); err != nil {
		t.Fatal(err)
	}
	err := api.RegisterSessionAliases(r)
	if err == nil || !strings.Contains(err.Error(), "no /sessions alias") {
		t.Fatalf("err = %v, want a refusal naming the missing alias", err)
	}
}

// TestSessionsPathOf: the /sessions path of a session path.
func TestSessionsPathOf(t *testing.T) {
	t.Parallel()
	for in, want := range map[string]string{
		ConversationsPath:               SessionsPath,
		ConversationPath:                SessionPath,
		ConversationAgentDismissPath:    SessionPath + "/agents/{agentID}/dismiss",
		ConversationMessageRedirectPath: SessionPath + "/messages/{n}/redirect",
		ConversationParticipantPath:     SessionPath + "/participants/{userID}",
		ProjectPermissionRulesPath:      ProjectPermissionRulesPath,
		SessionInvitationsPath:          SessionInvitationsPath,
	} {
		if got := SessionsPathOf(in); got != want {
			t.Errorf("SessionsPathOf(%s) = %s, want %s", in, got, want)
		}
	}
}

// TestSessionsAlwaysAllowNamesUndeliveredSessions: the /sessions answer to an
// always-allow whose rule a running harness did not take says
// undelivered_sessions, not undelivered_conversations.
func TestSessionsAlwaysAllowNamesUndeliveredSessions(t *testing.T) {
	// Serial: shortRetries sets the package variable ruleRetryWait.
	shortRetries(t)
	var fail atomic.Bool
	rig := newPermissionRigWith(t, nil, func(l LabLauncher) LabLauncher { return flakyRules{l, &fail} })
	a := rig.create(t, "run echo one")
	req := rig.waitPending(t, a.ID)
	fail.Store(true)
	b, _ := json.Marshal(map[string]string{"suggestion_id": "s0"})
	path := strings.Replace(sessionPath(SessionsPathOf(ConversationAlwaysAllowPath), rig.project, a.ID), "{requestID}", req.RequestID, 1)
	rec := rig.do(t, http.MethodPost, path, string(b))
	if rec.Code != http.StatusOK {
		t.Fatalf("always allow = %d: %s", rec.Code, rec.Body)
	}
	var out struct {
		Sessions      []string `json:"undelivered_sessions"`
		Conversations []string `json:"undelivered_conversations"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil || len(out.Sessions) != 1 || out.Sessions[0] != a.ID || out.Conversations != nil {
		t.Fatalf("answer = %s, want the session in undelivered_sessions and no undelivered_sessions", rec.Body)
	}
	rig.waitTurns(t, a.ID, 1)
}

// TestCheckConvertPairsRefusesAPairThatDoesNotConvert: a copy that differs in
// more than tags stops registration, naming the type.
func TestCheckConvertPairsRefusesAPairThatDoesNotConvert(t *testing.T) {
	t.Parallel()
	type a struct{ X int }
	type b struct{ X string }
	if err := checkConvertPairs([]convertPair{{"ok", convertible[a, a]()}}); err != nil {
		t.Fatalf("a convertible pair refused: %v", err)
	}
	err := checkConvertPairs([]convertPair{{"ok", true}, {"Bad", convertible[a, b]()}})
	if err == nil || !strings.Contains(err.Error(), "Bad") {
		t.Fatalf("err = %v, want a refusal naming Bad", err)
	}
	if err := sessionTypesConvert(); err != nil {
		t.Fatalf("the real pairs: %v", err)
	}
}
