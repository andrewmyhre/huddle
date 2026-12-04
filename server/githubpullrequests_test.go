package server

import (
	"testing"

	"github.com/jackc/pgx/v5/pgtype"

	"github.com/andrewmyhre/huddle/db/sqlc"
	harnessv1 "github.com/andrewmyhre/huddle/harness/gen/harnessv1"
)

// IMM-2954: the pull request URL a tool prints is kept as the session's
// reported pull request; the session reads show the chip data.

func TestPullRequestFromOutput(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name, in, repo string
		n              int
		ok             bool
	}{
		{"gh pr create output", "Creating pull request for feat/x into main in Acme/Web\n\nhttps://github.com/Acme/Web/pull/42\n", "acme/web", 42, true},
		{"the last of several", "see https://github.com/acme/web/pull/1 and https://github.com/acme/web/pull/2", "acme/web", 2, true},
		{"followed by a path", "https://github.com/acme/web/pull/9/files", "acme/web", 9, true},
		{"an issue is not a pull request", "https://github.com/acme/web/issues/42", "", 0, false},
		{"another host", "https://evil.example/acme/web/pull/42 https://github.com.evil.example/acme/web/pull/42", "", 0, false},
		{"http is not https", "http://github.com/acme/web/pull/42", "", 0, false},
		{"dot owner", "https://github.com/../web/pull/42", "", 0, false},
		{"number zero", "https://github.com/acme/web/pull/0", "", 0, false},
		{"number too long", "https://github.com/acme/web/pull/12345678901", "", 0, false},
		{"none", "nothing here", "", 0, false},
	}
	for _, c := range cases {
		repo, n, ok := pullRequestFromOutput(c.in)
		if repo != c.repo || n != c.n || ok != c.ok {
			t.Errorf("%s: got %q %d %v, want %q %d %v", c.name, repo, n, ok, c.repo, c.n, c.ok)
		}
	}
}

func TestCheckOutcome(t *testing.T) {
	t.Parallel()
	for _, c := range []struct{ status, conclusion, want string }{
		{"completed", "success", "success"}, {"completed", "neutral", "success"}, {"completed", "skipped", "success"},
		{"completed", "failure", "failure"}, {"completed", "cancelled", "failure"}, {"completed", "timed_out", "failure"}, {"completed", "", "failure"},
		{"in_progress", "", "pending"}, {"queued", "", "pending"}, {"in_progress", "success", "pending"},
	} {
		if got := checkOutcome(c.status, c.conclusion); got != c.want {
			t.Errorf("checkOutcome(%q, %q) = %q, want %q", c.status, c.conclusion, got, c.want)
		}
	}
}

// Killed by: deleting the ToolFinished hook in record (nothing stored);
// dropping the Generation fence from the write (the superseded run's URL is
// stored); dropping the SUCCEEDED status test (a failed tool's text is stored).
func TestReportedPullRequestIsStoredFromAToolsOutput(t *testing.T) {
	t.Parallel()
	rig := newActivityRig(t, &sessionPlan{hang: map[int]bool{1: true}})
	c := rig.create(t, "go")
	s := rig.liveSession(t)
	id := mustUUID(t, c.ID)
	stored := func() (sqlc.SetSessionPullRequestParams, bool) {
		rig.db.mu.Lock()
		defer rig.db.mu.Unlock()
		p, ok := rig.db.reportedPRs[id]
		return p, ok
	}
	s.send(agentEvent("main", 1, &harnessv1.ToolFinished{ToolCallId: "t1", Status: harnessv1.ToolStatus_ERRORED, Output: "https://github.com/acme/web/pull/5"}))
	rig.barrier(t, s, c.ID)
	if p, ok := stored(); ok {
		t.Fatalf("a failed tool's output was stored: %+v", p)
	}
	s.send(agentEvent("main", 2, &harnessv1.ToolFinished{ToolCallId: "t2", Status: harnessv1.ToolStatus_SUCCEEDED, Output: "https://github.com/Acme/Web/pull/42\n"}))
	rig.barrier(t, s, c.ID)
	p, ok := stored()
	if !ok || p.Repository != "acme/web" || p.Number != 42 {
		t.Fatalf("stored %+v, %v", p, ok)
	}

	// A new run took the session over: the old run's report is fenced out.
	run := rig.api.runner.activeSession(c.ID)
	rig.db.mu.Lock()
	row := rig.db.convs[id]
	row.Generation++
	rig.db.convs[id] = row
	rig.db.mu.Unlock()
	run.recordReportedPullRequest("https://github.com/acme/web/pull/99")
	if p, _ := stored(); p.Number != 42 {
		t.Fatalf("a superseded run's pull request was stored: %+v", p)
	}
}

// Killed by: dropping PullRequest from Conversation, from the project
// listing's fill, from the read's fill or from the Activity fill (one
// assertion each).
func TestSessionReadsShowThePullRequest(t *testing.T) {
	t.Parallel()
	rig := newActivityRig(t, &sessionPlan{hang: map[int]bool{1: true}})
	c := rig.create(t, "go")
	if c.PullRequest != nil {
		t.Fatalf("a session with none shows %+v", c.PullRequest)
	}
	rig.db.mu.Lock()
	rig.db.pullRequests = map[pgtype.UUID]sqlc.ListSessionPullRequestsRow{mustUUID(t, c.ID): {SessionID: mustUUID(t, c.ID), Repository: "acme/web", Number: 42, State: "open", Draft: true, Checks: "failure"}}
	rig.db.mu.Unlock()
	want := func(where string, p *SessionPullRequest) {
		t.Helper()
		if p == nil || p.Number != 42 || p.URL != "https://github.com/acme/web/pull/42" || p.State != "open" || !p.Draft || p.Checks != "failure" || p.Repository != "acme/web" {
			t.Errorf("%s shows %+v", where, p)
		}
	}
	want("the session read", rig.get(t, c.ID).Body.Conversation.PullRequest)
	if ss := rig.listProject(t); len(ss) != 1 {
		t.Fatalf("project listing: %+v", ss)
	} else {
		want("the project listing", ss[0].PullRequest)
	}
	if ss := rig.list(t, ""); len(ss) != 1 {
		t.Fatalf("activity: %+v", ss)
	} else {
		want("the Activity listing", ss[0].PullRequest)
	}
}
