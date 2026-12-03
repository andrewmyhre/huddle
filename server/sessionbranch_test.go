package server

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/jackc/pgx/v5/pgtype"

	"github.com/andrewmyhre/huddle/db"
	harnessv1 "github.com/andrewmyhre/huddle/harness/gen/harnessv1"
)

// IMM-2952: the branch the harness reports is stored per session and shown on
// the session read, the project listing and the Activity listing.

func sendBranch(s *fakeLabSession, branch string) {
	s.send(&harnessv1.FromHarness{Msg: &harnessv1.FromHarness_BranchReport{BranchReport: &harnessv1.BranchReport{Branch: branch}}})
}

func (rig *convAPIRig) storedBranch(id string) string {
	rig.db.mu.Lock()
	defer rig.db.mu.Unlock()
	return rig.db.branches[mustUUIDNoT(id)]
}

// barrier returns once the run's loop has handled everything the fake harness
// sent before it. The loop reads the stream in order, so an agent event sent
// after a report is stored only after the report was handled; waiting for it
// replaces a wait for the report's own effect, which never comes when the
// report is not handled (the wait then times out instead of the assertion
// after it failing).
func (rig *convAPIRig) barrier(t *testing.T, s *fakeLabSession, id string) {
	t.Helper()
	// The wait is for THIS barrier event, found by its own text. Counting
	// stored events is not enough: the run stores other events of its own
	// (the turn's) on the writer's schedule, and one of them flushing after
	// the count was taken satisfies "more than before" while the barrier
	// event, and so everything the loop handled ahead of it, is not yet
	// proven (seen once on a loaded CI node: the stored branch read "").
	n := barrierSeq.Add(1)
	marker := fmt.Sprintf("barrier-%d", n)
	s.send(agentEvent("main", uint64(100000+n), &harnessv1.Thought{Text: marker}))
	waitUntil(t, "the barrier event stored", func() bool {
		for _, e := range rig.db.storedEvents(id) {
			if bytes.Contains(e.Event, []byte(marker)) {
				return true
			}
		}
		return false
	})
}

// barrierSeq numbers barrier events across the package's parallel tests: it
// is both the event's seq offset and its marker, so none is mistaken for
// another's.
var barrierSeq atomic.Int64

func (rig *convAPIRig) listProject(t *testing.T) []Conversation {
	t.Helper()
	rec := rig.do(t, http.MethodGet, convPath(ConversationsPath, rig.project, "")+"?top_level=false", "")
	if rec.Code != http.StatusOK {
		t.Fatalf("list = %d: %s", rec.Code, rec.Body)
	}
	var out ListConversationsOutput
	if err := json.Unmarshal(rec.Body.Bytes(), &out.Body); err != nil {
		t.Fatal(err)
	}
	return out.Body.Sessions
}

func TestCleanBranch(t *testing.T) {
	t.Parallel()
	long := strings.Repeat("a", 254) + "é" // 256 bytes: the rune straddles the cap
	cases := []struct{ name, in, want string }{
		{"plain", "feat/imm-2952-session-branch", "feat/imm-2952-session-branch"},
		{"trimmed", "  main \n", "main"},
		{"empty", "", ""},
		{"blank", "   ", ""},
		{"control character is not a branch", "ma\x1bin", ""},
		{"newline inside is not a branch", "a\nb", ""},
		{"bidi override is not a branch", "feat/\u202eevil", ""},
		{"bidi isolate is not a branch", "a\u2066b", ""},
		{"zero-width space is not a branch", "ma\u200bin", ""},
		{"zero-width joiner is not a branch", "a\u200db", ""},
		{"byte order mark is not a branch", "\ufeffmain", ""},
		{"line separator is not a branch", "a\u2028b", ""},
		{"paragraph separator is not a branch", "a\u2029b", ""},
		{"ordinary non-ASCII is a branch", "feat/caf\u00e9-\u65e5\u672c", "feat/caf\u00e9-\u65e5\u672c"},
		{"cut at a rune boundary under the cap", long, strings.Repeat("a", 254)},
		{"exactly at the cap is kept", strings.Repeat("b", 255), strings.Repeat("b", 255)},
		{"over the cap is cut to it", strings.Repeat("b", 400), strings.Repeat("b", 255)},
	}
	for _, c := range cases {
		if got := cleanBranch(c.in, nil); got != c.want {
			t.Errorf("%s: cleanBranch(%q) = %q, want %q", c.name, c.in, got, c.want)
		}
	}
	// The scrubber runs on what is kept, and a branch a control character
	// refuses is never handed to it.
	if got := cleanBranch("tok-SECRET", func(s string) string { return strings.ReplaceAll(s, "SECRET", "[redacted]") }); got != "tok-[redacted]" {
		t.Errorf("scrubbed = %q", got)
	}
	called := false
	cleanBranch("a\x00b", func(s string) string { called = true; return s })
	if called {
		t.Error("the scrubber ran on a refused branch")
	}
}

// Killed by: deleting the GetBranchReport case in the run's loop (the stored
// branch assertion, which runs after a later event proves the loop read the
// report: an assertion, not a wait that times out); returning "" from
// cleanBranch (the value assertions); dropping Branch from Conversation, from
// the Activity fill or from the listing's fill (one assertion each below).
func TestBranchReportIsStoredAndShownEverywhere(t *testing.T) {
	t.Parallel()
	rig := newActivityRig(t, &sessionPlan{hang: map[int]bool{1: true}})
	c := rig.create(t, "go")
	if c.Branch != "" {
		t.Fatalf("a session that has reported no branch shows %q", c.Branch)
	}
	s := rig.liveSession(t)
	sendBranch(s, "feat/imm-2952-session-branch")
	rig.barrier(t, s, c.ID)
	if got := rig.storedBranch(c.ID); got != "feat/imm-2952-session-branch" {
		t.Fatalf("stored %q", got)
	}
	if got := rig.get(t, c.ID).Body.Conversation.Branch; got != "feat/imm-2952-session-branch" {
		t.Errorf("the session read shows %q", got)
	}
	if ss := rig.listProject(t); len(ss) != 1 || ss[0].Branch != "feat/imm-2952-session-branch" {
		t.Errorf("the project listing shows %+v", ss)
	}
	if ss := rig.list(t, ""); len(ss) != 1 || ss[0].Branch != "feat/imm-2952-session-branch" {
		t.Errorf("the Activity listing shows %+v", ss)
	}

	// A change replaces it; an empty report (a detached HEAD) clears it, and
	// a cleared branch is absent from the JSON, not an empty string.
	sendBranch(s, "main")
	rig.barrier(t, s, c.ID)
	if got := rig.storedBranch(c.ID); got != "main" {
		t.Fatalf("after a change stored %q", got)
	}
	sendBranch(s, "")
	rig.barrier(t, s, c.ID)
	if got := rig.storedBranch(c.ID); got != "" {
		t.Fatalf("a cleared branch is stored as %q", got)
	}
	if got := rig.get(t, c.ID).Body.Conversation.Branch; got != "" {
		t.Errorf("a cleared branch still shows %q", got)
	}
	rec := rig.do(t, http.MethodGet, ActivityPath, "")
	if strings.Contains(rec.Body.String(), `"branch"`) {
		t.Errorf("an empty branch is present in the Activity JSON: %s", rec.Body)
	}
}

// Killed by: dropping Generation from the SetSessionBranch params (the old
// run's report then overwrites the new run's branch).
func TestBranchReportOfASupersededRunIsIgnored(t *testing.T) {
	t.Parallel()
	rig := newActivityRig(t, &sessionPlan{hang: map[int]bool{1: true}})
	c := rig.create(t, "go")
	rig.liveSession(t)
	run := rig.api.runner.activeSession(c.ID)
	if run == nil {
		t.Fatal("no run in flight")
	}
	// Seeded directly, so the test needs no wait: with Generation dropped the
	// write is fenced out and "first" never lands, which the assertion sees.
	run.recordBranch(&harnessv1.BranchReport{Branch: "first"})
	if got := rig.storedBranch(c.ID); got != "first" {
		t.Fatalf("the seeding write stored %q", got)
	}
	// A new run took the session over: the stored generation moved on.
	rig.db.mu.Lock()
	id := mustUUID(t, c.ID)
	row := rig.db.convs[id]
	row.Generation++
	rig.db.convs[id] = row
	rig.db.mu.Unlock()
	// Called directly, so the write has happened (or been refused) when it returns.
	run.recordBranch(&harnessv1.BranchReport{Branch: "stale"})
	if got := rig.storedBranch(c.ID); got != "first" {
		t.Fatalf("a superseded run's branch was stored: %q", got)
	}
}

// Killed by: swapping the control-character check (the scrub assertion
// cannot see it) and by returning the raw branch (the credential below
// reaches the store).
func TestBranchReportIsCleanedBeforeItIsStored(t *testing.T) {
	t.Parallel()
	rig := newActivityRig(t, &sessionPlan{hang: map[int]bool{1: true}})
	c := rig.create(t, "go")
	s := rig.liveSession(t)
	sendBranch(s, "feat/"+strings.Repeat("x", 400))
	rig.barrier(t, s, c.ID)
	if got := rig.storedBranch(c.ID); len(got) != maxBranchBytes || !strings.HasPrefix(got, "feat/x") {
		t.Fatalf("stored %d bytes %q", len(got), got)
	}
	sendBranch(s, "bad\x07name")
	rig.barrier(t, s, c.ID)
	if got := rig.storedBranch(c.ID); got != "" {
		t.Fatalf("a branch with a control character was stored as %q", got)
	}
}

// The listing reads only the ids of rows the caller may read: a branch of a
// session in a project the caller cannot see is neither listed nor
// leaked. Killed by: asking for every branch instead of the page's ids (the
// other project's branch appears) and by filling the branch before the
// readable set is applied.
func TestBranchIsScopedLikeItsRow(t *testing.T) {
	t.Parallel()
	rig := newActivityRig(t, &sessionPlan{})
	mine := rig.stored(t, rig.project, SessionIdle, "claude-test", activityT0)
	theirs := rig.stored(t, rig.other, SessionIdle, "claude-test", activityT0.Add(1))
	rig.db.mu.Lock()
	rig.db.branches = map[pgtype.UUID]string{mustUUID(t, mine): "mine/branch", mustUUID(t, theirs): "secret/other-org-branch"}
	rig.db.mu.Unlock()
	// Only organization A's Owner binding: organization B's session is not readable.
	rig.bindAs(t, db.Binding{Role: db.OrganizationOwnerRole, Domain: db.OrganizationDomain(mustUUID(t, rig.orgA))})
	rec := rig.do(t, http.MethodGet, ActivityPath+"?status=idle", "")
	if rec.Code != http.StatusOK {
		t.Fatalf("%d: %s", rec.Code, rec.Body)
	}
	if strings.Contains(rec.Body.String(), "secret/other-org-branch") || strings.Contains(rec.Body.String(), theirs) {
		t.Fatalf("the other organization's session or branch leaked: %s", rec.Body)
	}
	if !strings.Contains(rec.Body.String(), `"branch":"mine/branch"`) {
		t.Fatalf("the readable session's branch is missing: %s", rec.Body)
	}
	// The same for the project listing of a project the caller reads: only its own sessions.
	if ss := rig.listProject(t); len(ss) != 1 || ss[0].Branch != "mine/branch" {
		t.Fatalf("project listing: %+v", ss)
	}
}

// A store that cannot read branches fails the listing loudly (500), rather than
// showing sessions that look branchless.
func TestBranchReadFailureFailsTheListing(t *testing.T) {
	t.Parallel()
	rig := newActivityRig(t, &sessionPlan{})
	rig.stored(t, rig.project, SessionIdle, "claude-test", activityT0)
	rig.db.mu.Lock()
	rig.db.failBranches = true
	rig.db.mu.Unlock()
	if rec := rig.do(t, http.MethodGet, ActivityPath+"?status=idle", ""); rec.Code != http.StatusInternalServerError {
		t.Fatalf("Activity = %d: %s", rec.Code, rec.Body)
	}
	if rec := rig.do(t, http.MethodGet, convPath(ConversationsPath, rig.project, ""), ""); rec.Code != http.StatusInternalServerError {
		t.Fatalf("list = %d: %s", rec.Code, rec.Body)
	}
}

// A failed branch write is logged, and nothing else happens: the session
// carries on and the next report writes again. Killed by: dropping the log
// line (the log assertion) and by returning early before the write (the
// recovery assertion).
func TestBranchWriteFailureIsLoggedAndTheNextReportWrites(t *testing.T) {
	t.Parallel()
	rig := newActivityRig(t, &sessionPlan{hang: map[int]bool{1: true}})
	c := rig.create(t, "go")
	rig.liveSession(t)
	run := rig.api.runner.activeSession(c.ID)
	rig.db.mu.Lock()
	rig.db.failBranchWrite = true
	rig.db.mu.Unlock()
	run.recordBranch(&harnessv1.BranchReport{Branch: "lost"})
	if got := rig.storedBranch(c.ID); got != "" {
		t.Fatalf("a failed write stored %q", got)
	}
	warned := false
	for _, line := range strings.Split(rig.logs.String(), "\n") {
		if strings.Contains(line, "store the reported branch failed") && strings.Contains(strings.ToLower(line), "warn") {
			warned = true
		}
	}
	if !warned {
		t.Errorf("the failure was not logged as a warning: %s", rig.logs.String())
	}
	rig.db.mu.Lock()
	rig.db.failBranchWrite = false
	rig.db.mu.Unlock()
	run.recordBranch(&harnessv1.BranchReport{Branch: "found"})
	if got := rig.storedBranch(c.ID); got != "found" {
		t.Fatalf("the next report stored %q", got)
	}
}
