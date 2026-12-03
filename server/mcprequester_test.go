package server

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/andrewmyhre/huddle/db/sqlc"
	harnessv1 "github.com/andrewmyhre/huddle/harness/gen/harnessv1"
)

// IMM-2782: a personal MCP call goes through only when the person who asked
// for the current turn owns the connection (mcprequester.go). Each test row is
// one row of the issue's table of who the requester is, and the Kills lines
// name the guard each one mutates.

// turnPrompt is a message of the run: author, whether the harness was given it
// and whether the agent took it in, and whether its turn is over.
func turnPrompt(n int, author string, sent, consumed, done bool) labPrompt {
	p := labPrompt{n: n, id: "p" + string(rune('0'+n)), author: author, sent: sent, done: done}
	if consumed {
		p.consumedAt = time.Now()
	}
	return p
}

// setTurn replaces the run's messages and whether its harness says when the
// agent takes one in.
func setTurn(r *sessionRun, consumedCapable bool, ps ...labPrompt) {
	r.mu.Lock()
	r.prompts, r.consumedCapable = ps, consumedCapable
	r.mu.Unlock()
}

// tokenServers is an MCPServers that also knows who created each token.
type tokenServers struct {
	MCPServers
	creators map[string]string
	err      error
}

func (t *tokenServers) ProjectTokenCreator(_ context.Context, _, name string) (string, bool, error) {
	if t.err != nil {
		return "", false, t.err
	}
	by, ok := t.creators[name]
	return by, ok, nil
}

// requesterRig is alice's session with her personal my_gmail and the project's
// docs, and its run, whose messages each test sets.
func requesterRig(t *testing.T, creators map[string]string) (*partRig, *sessionRun) {
	t.Helper()
	rig, id := personalRefusalRig(t)
	rig.api.runner.mcp = &mcpProxy{servers: &tokenServers{MCPServers: rig.api.runner.mcp.servers, creators: creators}, client: rig.api.runner.mcp.client}
	rig.api.runner.names = func(_ context.Context, subjects []string) ([]sqlc.User, error) {
		var out []sqlc.User
		for _, s := range subjects {
			if s == alice {
				out = append(out, sqlc.User{Subject: alice, Name: "Alice"})
			}
		}
		return out, nil
	}
	r := rig.api.runner.activeSession(id)
	if r == nil {
		t.Fatal("no run")
	}
	return rig, r
}

// TestPersonalCallByRequester is one row per kind of turn. Kills: dropping the
// personal branch from mcpCheck (assertion: bob's turn is let through),
// comparing the requester with nobody in particular, such as always allowing a
// person (assertion on the rows where the author is not the owner), counting a
// message the agent has not taken in (assertion: the queued row), ignoring the
// done flag (assertion: the finished row), reading the several-people rule
// away (assertion: the folded row), and the token rows below.
func TestPersonalCallByRequester(t *testing.T) {
	t.Parallel()
	type row struct {
		name            string
		consumedCapable bool
		prompts         []labPrompt
		allow           bool
		// reason is a word the refusal says.
		reason string
	}
	for _, c := range []row{
		{name: "the owner's own message", consumedCapable: true, prompts: []labPrompt{turnPrompt(1, alice, true, true, false)}, allow: true},
		{name: "another person's message", consumedCapable: true, prompts: []labPrompt{turnPrompt(1, bob, true, true, false)}, reason: "belongs to Alice"},
		{name: "a harness that does not say when a message is read, the owner", prompts: []labPrompt{turnPrompt(1, alice, true, false, false)}, allow: true},
		{name: "a harness that does not say when a message is read, another person", prompts: []labPrompt{turnPrompt(1, bob, true, false, false)}, reason: "belongs to Alice"},
		{name: "queued messages from the owner only", consumedCapable: true, prompts: []labPrompt{turnPrompt(1, alice, true, true, false), turnPrompt(2, alice, true, true, false)}, allow: true},
		{name: "queued messages from several people, the owner among them", consumedCapable: true, prompts: []labPrompt{turnPrompt(1, alice, true, true, false), turnPrompt(2, bob, true, true, false)}, reason: "several people"},
		{name: "queued messages from several people, the owner not among them", consumedCapable: true, prompts: []labPrompt{turnPrompt(1, bob, true, true, false), turnPrompt(2, carol, true, true, false)}, reason: "several people"},
		{name: "a message from another person the agent has not read yet", consumedCapable: true, prompts: []labPrompt{turnPrompt(1, alice, true, true, false), turnPrompt(2, bob, true, false, false)}, allow: true},
		{name: "a message from another person still waiting to be sent", consumedCapable: true, prompts: []labPrompt{turnPrompt(1, alice, true, true, false), turnPrompt(2, bob, false, false, false)}, allow: true},
		{name: "a finished turn of another person does not count for the owner's", consumedCapable: true, prompts: []labPrompt{turnPrompt(1, bob, true, true, true), turnPrompt(2, alice, true, true, false)}, allow: true},
		{name: "queued messages from several people, the other first", consumedCapable: true, prompts: []labPrompt{turnPrompt(1, bob, true, true, false), turnPrompt(2, alice, true, true, false)}, reason: "several people"},
		{name: "a turn the harness began itself after the owner's message", consumedCapable: true, prompts: []labPrompt{turnPrompt(1, alice, true, true, true)}, reason: "nobody who can own"},
		{name: "a turn the harness began itself after another person's message", consumedCapable: true, prompts: []labPrompt{turnPrompt(1, alice, true, true, true), turnPrompt(2, bob, true, true, true)}, reason: "nobody who can own"},
		{name: "no message at all", consumedCapable: true, reason: "nobody who can own"},
		{name: "a message with no author", consumedCapable: true, prompts: []labPrompt{turnPrompt(1, "", true, true, false)}, reason: "nobody who can own"},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			rig, r := requesterRig(t, nil)
			setTurn(r, c.consumedCapable, c.prompts...)
			res, kind, msg := r.mcpCheck(t.Context(), "my_gmail")
			if c.allow {
				if res == nil {
					t.Fatalf("the call was refused: %v %q", kind, msg)
				}
			} else {
				if res != nil || kind != harnessv1.McpErrorKind_MCP_ERROR_KIND_NOT_CONFIGURED {
					t.Fatalf("the call went through, or was refused with %v", kind)
				}
				if !strings.Contains(msg, c.reason) || !strings.Contains(msg, "my_gmail") || !strings.Contains(msg, "Ask Alice to send this request") {
					t.Errorf("refusal = %q, want my_gmail, %q and who to ask", msg, c.reason)
				}
			}
			// A project server is not personal: whoever asked, it is callable.
			if !callable(t, rig, r.idStr, "docs") {
				t.Error("the requester check took a project server with it")
			}
		})
	}
}

// A message a project token sent acts for the person who created the token.
// Kills: using the token's own name as the person (assertion: a token never
// owns), not looking the creator up (assertion), letting an unknown or unread
// token through (assertion on the last three rows).
func TestPersonalCallByTokenRequester(t *testing.T) {
	t.Parallel()
	type row struct {
		name     string
		creators map[string]string
		err      error
		allow    bool
		reason   string
	}
	for _, c := range []row{
		{name: "a token the owner created", creators: map[string]string{"ci": alice}, allow: true},
		{name: "a token another person created", creators: map[string]string{"ci": bob}, reason: "belongs to Alice"},
		{name: "a token made by a token", creators: map[string]string{"ci": "token:other"}, reason: "nobody who can own"},
		{name: "a token that is gone", creators: map[string]string{}, reason: "nobody who can own"},
		{name: "a creator that cannot be read", err: errors.New("db down"), reason: "could not be read"},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			_, r := requesterRig(t, c.creators)
			if c.err != nil {
				r.c.mcp.servers.(*tokenServers).err = c.err
			}
			setTurn(r, true, turnPrompt(1, "token:ci", true, true, false))
			res, _, msg := r.mcpCheck(t.Context(), "my_gmail")
			if c.allow != (res != nil) {
				t.Fatalf("allowed = %v, want %v (%q)", res != nil, c.allow, msg)
			}
			if !c.allow && !strings.Contains(msg, c.reason) {
				t.Errorf("refusal = %q, want %q", msg, c.reason)
			}
		})
	}
	t.Run("a store that cannot read tokens finds none", func(t *testing.T) {
		t.Parallel()
		_, r := requesterRig(t, nil)
		r.c.mcp = &mcpProxy{servers: r.c.mcp.servers.(*tokenServers).MCPServers, client: r.c.mcp.client}
		setTurn(r, true, turnPrompt(1, "token:ci", true, true, false))
		if res, _, _ := r.mcpCheck(t.Context(), "my_gmail"); res != nil {
			t.Fatal("a token's message reached the owner's server with no way to read its creator")
		}
	})
}

// A turn captured when the request arrived is the one judged, even when the
// next message is taken in before the request is served (the MCP goroutine
// runs later). Kills: reading the turn at serve time (assertion: the owner's
// call is refused, or bob's let through).
func TestPersonalCallJudgedByTheTurnAtReceipt(t *testing.T) {
	t.Parallel()
	_, r := requesterRig(t, nil)
	setTurn(r, true, turnPrompt(1, alice, true, true, false))
	turn := r.captureTurn()
	// Bob's message is taken in before the request is served.
	setTurn(r, true, turnPrompt(1, alice, true, true, false), turnPrompt(2, bob, true, true, false))
	if res, _, msg := r.mcpCheck(withMCPTurn(t.Context(), turn), "my_gmail"); res == nil {
		t.Fatalf("the owner's request was refused for a later message: %q", msg)
	}
	if res, _, _ := r.mcpCheck(t.Context(), "my_gmail"); res != nil {
		t.Fatal("served now, the two people's turn was let through")
	}
	setTurn(r, true, turnPrompt(1, bob, true, true, false))
	bobs := r.captureTurn()
	setTurn(r, true, turnPrompt(1, alice, true, true, false))
	if res, _, _ := r.mcpCheck(withMCPTurn(t.Context(), bobs), "my_gmail"); res != nil {
		t.Fatal("bob's request was let through because the owner's turn started before it was served")
	}
}

// A child launched again from its row has nobody for a requester: the parent's
// turn is not stored, and its own author is the starter. A root has none fixed.
// Kills: not setting it on a child's relaunch (assertion), setting it on a root (assertion).
func TestResumedChildHasNoRequester(t *testing.T) {
	t.Parallel()
	_, r := requesterRig(t, nil)
	r.mcpRequester = resumedChildRequester()
	setTurn(r, true, turnPrompt(1, alice, true, true, false))
	res, _, msg := r.mcpCheck(t.Context(), "my_gmail")
	if res != nil || !strings.Contains(msg, "nobody who can own") {
		t.Fatalf("a resumed child's call = %v %q, want refused for nobody", res != nil, msg)
	}
	if q := resumedChildRequester(); !q.fixed || q.who != "" {
		t.Errorf("resumedChildRequester = %+v", q)
	}
}

// A child's calls carry the requester of the parent's turn that dispatched it,
// fixed at launch: its own message, authored by the starter, changes nothing.
// Kills: resolving the child's own turn instead of the fixed requester
// (assertion: the bob-dispatched child is let through), not setting fixed in
// the dispatch (assertion), not carrying the plan's requester onto the run
// (assertion).
func TestPersonalCallByChildRequester(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name   string
		parent []labPrompt
		allow  bool
	}{
		{name: "dispatched in the owner's turn", parent: []labPrompt{turnPrompt(1, alice, true, true, false)}, allow: true},
		{name: "dispatched in another person's turn", parent: []labPrompt{turnPrompt(1, bob, true, true, false)}},
		{name: "dispatched in a turn of several people", parent: []labPrompt{turnPrompt(1, alice, true, true, false), turnPrompt(2, bob, true, true, false)}},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			rig := newDispatchAPIRig(t, nil)
			withPersonal(rig.api, newPersonalSource())
			parent := rig.api.runner.activeSession(rig.parent.ID)
			if parent == nil {
				t.Fatal("no parent run")
			}
			setTurn(parent, true, c.parent...)
			// The child's turn stays open, so its run is there to read.
			rig.launcher.onPrompt = func(s *fakeLabSession, promptID string) {
				if l := s.promptList(); len(l) > 0 && (strings.Contains(l[0], "|parent task") || strings.Contains(l[0], "|work")) {
					return
				}
				rig.plan.answer(s, promptID)
			}
			sendDispatch(rig.ps, "d1", "work")
			waitUntil(t, "the child", func() bool { return rig.childCount() == 1 })
			child := rig.child(t)
			var run *sessionRun
			waitUntil(t, "the child's run", func() bool {
				run = rig.api.runner.activeSession(uuidString(child.ID))
				return run != nil
			})
			run.mu.Lock()
			got := run.mcpRequester
			run.mu.Unlock()
			if !got.fixed || (got.who == alice) != c.allow {
				t.Fatalf("the child's requester = %+v, want fixed and allowed = %v", got, c.allow)
			}
			// Its own message was sent by the starter, and still does not
			// make the owner the requester of a turn someone else asked for.
			setTurn(run, true, turnPrompt(1, alice, true, true, false))
			if r := run.requesterNow(t.Context()); (r.who == alice) != c.allow {
				t.Errorf("requesterNow = %+v after the child's own message, want allowed = %v", r, c.allow)
			}
		})
	}
}

// Who joins or leaves does not matter: the owner's turn is served and another
// person's is not, before, while and after a person is in the session, and
// nothing is posted about it.
// Kills: a participants rule left in mcpCheck (assertion: the owner is
// refused with someone in), a refusal mark left on a join (assertion: a
// leave does not bring the server back).
func TestPersonalCallIgnoresWhoIsInTheSession(t *testing.T) {
	t.Parallel()
	rig, r := requesterRig(t, nil)
	rig.authz.setFor(bob, grantsIn(rig.project, convCreate, convRead, msgCreate, msgRead, convPatch))
	ownersTurn := func() bool {
		setTurn(r, true, turnPrompt(1, alice, true, true, false))
		res, _, _ := r.mcpCheck(t.Context(), "my_gmail")
		return res != nil
	}
	bobsTurn := func() bool {
		setTurn(r, true, turnPrompt(1, bob, true, true, false))
		res, _, _ := r.mcpCheck(t.Context(), "my_gmail")
		return res != nil
	}
	if !ownersTurn() || bobsTurn() {
		t.Fatal("alone: the owner's turn must be served and bob's not")
	}
	if rec := rig.invite(t, alice, r.idStr, bob); rec.Code != http.StatusCreated {
		t.Fatalf("invite = %d: %s", rec.Code, rec.Body)
	}
	if !ownersTurn() || bobsTurn() {
		t.Fatal("invited: the owner's turn must still be served and bob's not")
	}
	if rec := rig.post(t, bob, ConversationParticipantJoinPath, r.idStr); rec.Code != http.StatusOK {
		t.Fatalf("join = %d: %s", rec.Code, rec.Body)
	}
	if !ownersTurn() || bobsTurn() {
		t.Fatal("joined: the owner's turn must still be served and bob's not")
	}
	if rec := rig.post(t, bob, ConversationParticipantLeavePath, r.idStr); rec.Code != http.StatusOK {
		t.Fatalf("leave = %d: %s", rec.Code, rec.Body)
	}
	if !ownersTurn() || bobsTurn() {
		t.Fatal("left: the owner's turn must still be served and bob's not")
	}
	if !r.mcpAllows("my_gmail") {
		t.Error("the personal server left the session's list")
	}
}

// The refusal reaches the agent through the proxy as a not-configured error
// with the words, for a list and for a call.
// Kills: checking the requester in mcpList (assertion: bob's list refused),
// skipping the check in mcpCallTool (assertion: the call dials).
func TestPersonalCallRefusalReachesTheAgent(t *testing.T) {
	t.Parallel()
	rig, r := requesterRig(t, nil)
	client := rig.api.runner.mcp.client.(*fakeMCPClient)
	setTurn(r, true, turnPrompt(1, bob, true, true, false))
	// A list names tools only, and the harness keeps it: bob's turn may list.
	if _, kind, msg := r.mcpList(t.Context(), "my_gmail"); kind != 0 {
		t.Fatalf("bob's list = %v %q, want tools", kind, msg)
	}
	out := r.mcpCallTool(t.Context(), &harnessv1.McpCallTool{RequestId: "c1", Server: "my_gmail", Tool: "send", ArgumentsJson: "{}"})
	if out.GetErrorKind() != harnessv1.McpErrorKind_MCP_ERROR_KIND_NOT_CONFIGURED || !strings.Contains(out.GetError(), "belongs to Alice") {
		t.Fatalf("call = %v %q", out.GetErrorKind(), out.GetError())
	}
	client.mu.Lock()
	calls := len(client.calls)
	client.mu.Unlock()
	if calls != 0 {
		t.Errorf("a refused call reached the server %d times", calls)
	}
	setTurn(r, true, turnPrompt(1, alice, true, true, false))
	if _, kind, msg := r.mcpList(t.Context(), "my_gmail"); kind != 0 {
		t.Errorf("the owner's list = %v %q, want tools", kind, msg)
	}
}

// A child session resumed through the API gets nobody for a requester, a root
// resumed the same way gets its own turns' authors.
// Kills: dropping the relaunch rule in sessions.go (assertion: the child's
// requester is alice).
func TestResumedChildThroughTheAPIHasNoRequester(t *testing.T) {
	t.Parallel()
	for _, child := range []bool{true, false} {
		rig, id := personalRefusalRig(t)
		if rec := rig.post(t, alice, ConversationStopPath, id); rec.Code != http.StatusOK {
			t.Fatalf("stop = %d", rec.Code)
		}
		if rec := rig.resumeConv(t, id); rec.Code != http.StatusOK {
			t.Fatalf("reopen = %d: %s", rec.Code, rec.Body)
		}
		if child {
			rig.db.mu.Lock()
			uid := mustUUID(t, id)
			row := rig.db.convs[uid]
			row.ParentSessionID = mustUUID(t, "00000000-0000-4000-8000-0000000000d1")
			rig.db.convs[uid] = row
			rig.db.mu.Unlock()
		}
		if _, _, err := rig.api.resume(t.Context(), rig.storedRow(id), "again", alice, nil, nil, false, keyedSend{}); err != nil {
			t.Fatalf("resume (child %v): %v", child, err)
		}
		r := rig.api.runner.activeSession(id)
		if r == nil {
			t.Fatalf("child %v: no run", child)
		}
		r.mu.Lock()
		fixed := r.mcpRequester.fixed
		r.mu.Unlock()
		if fixed != child {
			t.Errorf("child %v: fixed requester = %v", child, fixed)
		}
	}
}
