package server

import (
	"context"
	"fmt"
	"testing"

	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/andrewmyhre/huddle/db/sqlc"
	"github.com/andrewmyhre/huddle/integrations"
	"github.com/andrewmyhre/huddle/integrations/github"
)

// IMM-2954 over Postgres: the webhook's events, through the real GitHub
// integration, the real repository links and the real sink, and the read the
// session API makes of what they stored.

type prRig struct {
	t                  *testing.T
	pool               *pgxpool.Pool
	q                  *sqlc.Queries
	gh                 *github.GitHub
	org                pgtype.UUID
	projA, projB       pgtype.UUID
	sessA, sessB, sess pgtype.UUID // sess: another session of project A, on no branch
}

func newPRRig(t *testing.T) *prRig {
	t.Helper()
	pool := testDBPool(t)
	ctx := context.Background()
	r := &prRig{t: t, pool: pool, q: sqlc.New(pool)}
	r.org, _ = newUUID()
	if _, err := r.q.CreateOrganization(ctx, sqlc.CreateOrganizationParams{ID: r.org, Slug: "ghpr", Name: "A", CreatedBy: testSub}); err != nil {
		t.Fatal(err)
	}
	mkProject := func(slug string) pgtype.UUID {
		id, _ := newUUID()
		if _, err := r.q.CreateProject(ctx, sqlc.CreateProjectParams{ID: id, Slug: slug, Name: slug, CreatedBy: testSub, OrganizationID: r.org}); err != nil {
			t.Fatal(err)
		}
		return id
	}
	r.projA, r.projB = mkProject("ghpr-a"), mkProject("ghpr-b")
	var integ pgtype.UUID
	if err := pool.QueryRow(ctx, `INSERT INTO organization_integrations (id, organization_id, kind, config, updated_by) VALUES (gen_random_uuid(), $1, 'github', '{"installation_id":1,"account_login":"acme"}'::jsonb, 'x') RETURNING id`, r.org).Scan(&integ); err != nil {
		t.Fatal(err)
	}
	// Project A links acme/web (id 12); project B links acme/api (id 11) only.
	r.link(integ, r.projA, "acme/web", 12)
	r.link(integ, r.projB, "acme/api", 11)
	r.sessA, r.sessB, r.sess = r.session(r.projA), r.session(r.projB), r.session(r.projA)
	r.gh = github.New()
	links := NewGitHubRepositoryLinks(pool)
	r.gh.WithRepositoryLinks(links).WithEventSink(NewGitHubPullRequests(pool, nil))
	return r
}

func (r *prRig) link(integ, project pgtype.UUID, repo string, id int) {
	r.t.Helper()
	if _, err := r.pool.Exec(context.Background(), `INSERT INTO project_integration_links (id, project_id, integration_id, resource_kind, resource_id, resource_label, created_by, resource_external_id)
		VALUES (gen_random_uuid(), $1, $2, 'repository', $3, $3, 'x', $4)`, project, integ, repo, fmt.Sprint(id)); err != nil {
		r.t.Fatal(err)
	}
}

func (r *prRig) session(project pgtype.UUID) pgtype.UUID {
	r.t.Helper()
	id, _ := newUUID()
	if _, err := r.q.CreateSession(context.Background(), sqlc.CreateSessionParams{ID: id, ProjectID: project, CreatedBy: "u", HarnessKind: LabHarnessClaude, ProviderName: "p", Model: "m", Status: "idle"}); err != nil {
		r.t.Fatal(err)
	}
	return id
}

func (r *prRig) branch(session pgtype.UUID, branch string) {
	r.t.Helper()
	if _, err := r.q.SetSessionBranch(context.Background(), sqlc.SetSessionBranchParams{SessionID: session, Generation: 1, Branch: branch}); err != nil {
		r.t.Fatal(err)
	}
}

func (r *prRig) fire(typ, delivery, body string) {
	r.t.Helper()
	if err := r.gh.Handle(context.Background(), noHost{}, integrations.Event{Kind: "github", Type: typ, Org: uuidString(r.org), ReplayKey: delivery, Payload: []byte(body)}); err != nil {
		r.t.Fatal(err)
	}
}

func prHookBody(repoID int, repo string, number int, state string, merged, draft bool, branch, sha, updated string) string {
	return fmt.Sprintf(`{"action":"synchronize","repository":{"id":%d,"full_name":%q},"pull_request":{"number":%d,"state":%q,"merged":%v,"draft":%v,"updated_at":%q,"head":{"ref":%q,"sha":%q,"repo":{"id":%d}}}}`,
		repoID, repo, number, state, merged, draft, updated, branch, sha, repoID)
}

// prForkBody is prHookBody for a pull request whose head is in another repository.
func prForkBody(repoID, headRepoID int, repo string, number int, branch, sha, updated string) string {
	return fmt.Sprintf(`{"action":"opened","repository":{"id":%d,"full_name":%q},"pull_request":{"number":%d,"state":"open","merged":false,"draft":false,"updated_at":%q,"head":{"ref":%q,"sha":%q,"repo":{"id":%d}}}}`,
		repoID, repo, number, updated, branch, sha, headRepoID)
}

func checkSuiteBody(repoID int, repo, branch, sha, status, conclusion string, prs ...int) string {
	list := ""
	for i, n := range prs {
		if i > 0 {
			list += ","
		}
		list += fmt.Sprintf(`{"number":%d}`, n)
	}
	return fmt.Sprintf(`{"action":"completed","repository":{"id":%d,"full_name":%q},"check_suite":{"head_branch":%q,"head_sha":%q,"status":%q,"conclusion":%q,"pull_requests":[%s]}}`, repoID, repo, branch, sha, status, conclusion, list)
}

type prRow struct {
	State, Checks, Branch, SHA string
	Draft                      bool
}

func (r *prRig) row(project pgtype.UUID, number int) (prRow, bool) {
	r.t.Helper()
	var p prRow
	err := r.pool.QueryRow(context.Background(), `SELECT state, checks, head_branch, head_sha, draft FROM github_pull_requests WHERE project_id = $1 AND number = $2`, project, number).Scan(&p.State, &p.Checks, &p.Branch, &p.SHA, &p.Draft)
	if err != nil {
		return p, false
	}
	return p, true
}

func (r *prRig) shown(session pgtype.UUID) *sqlc.ListSessionPullRequestsRow {
	r.t.Helper()
	rows, err := r.q.ListSessionPullRequests(context.Background(), []pgtype.UUID{session})
	if err != nil {
		r.t.Fatal(err)
	}
	if len(rows) == 0 {
		return nil
	}
	if len(rows) != 1 {
		r.t.Fatalf("%d rows for one session", len(rows))
	}
	return &rows[0]
}

// Killed by: making ProjectsForRepository's answer ignored (nothing stored);
// dropping the State assignment from the upsert (the closed event leaves open);
// dropping Draft from the event or the upsert.
func TestGitHubWebhookKeepsPullRequestState(t *testing.T) {
	t.Parallel()
	r := newPRRig(t)
	r.fire("pull_request", "d1", prHookBody(12, "Acme/Web", 7, "open", false, true, "feat/x", "s1", "2026-12-01T10:00:00Z"))
	got, ok := r.row(r.projA, 7)
	if !ok || got.State != "open" || !got.Draft || got.Branch != "feat/x" || got.SHA != "s1" || got.Checks != "none" {
		t.Fatalf("after open: %+v, %v", got, ok)
	}
	r.fire("pull_request", "d2", prHookBody(12, "Acme/Web", 7, "closed", true, false, "feat/x", "s1", "2026-12-01T11:00:00Z"))
	if got, _ := r.row(r.projA, 7); got.State != "merged" || got.Draft {
		t.Fatalf("after merge: %+v", got)
	}
	// Project B links another repository: it holds nothing of acme/web.
	if _, ok := r.row(r.projB, 7); ok {
		t.Error("another project's link received the pull request")
	}
	// An event with no numeric repository id cannot be keyed and is dropped,
	// whoever links the name (called on the sink: the webhook always has one).
	sink := NewGitHubPullRequests(r.pool, nil)
	if err := sink.RecordRepoEvent(context.Background(), github.RepoEvent{ProjectID: uuidString(r.projA), Delivery: "d9", Type: "pull_request", Repository: "acme/web", PRNumber: 9, HeadBranch: "b", HeadSHA: "s", State: "open"}); err != nil {
		t.Fatal(err)
	}
	if _, ok := r.row(r.projA, 9); ok {
		t.Error("an event with no repository id was stored")
	}
}

// Killed by: storing before the link lookup (the unlinked repository's row).
func TestGitHubWebhookIgnoresAnUnlinkedRepository(t *testing.T) {
	t.Parallel()
	r := newPRRig(t)
	r.fire("pull_request", "d1", prHookBody(99, "acme/secret", 3, "open", false, false, "feat/x", "s1", "2026-12-01T10:00:00Z"))
	r.fire("check_suite", "d2", checkSuiteBody(99, "acme/secret", "feat/x", "s1", "completed", "failure", 3))
	// The repository id decides, not the name: a recreated repository under a linked name has a new id.
	r.fire("pull_request", "d3", prHookBody(500, "acme/web", 4, "open", false, false, "feat/x", "s1", "2026-12-01T10:00:00Z"))
	for _, table := range []string{"github_pull_requests", "github_check_outcomes", "github_event_deliveries"} {
		var n int
		if err := r.pool.QueryRow(context.Background(), `SELECT count(*) FROM `+table).Scan(&n); err != nil || n != 0 {
			t.Errorf("%s holds %d rows (%v) after events for unlinked repositories", table, n, err)
		}
	}
}

// Killed by: dropping ClaimGitHubEventDelivery (the replayed failure undoes
// the later success: a check outcome carries no timestamp to refuse it);
// keying the claim without the project (the second project's event is dropped).
func TestGitHubWebhookAppliesADeliveryOnce(t *testing.T) {
	t.Parallel()
	r := newPRRig(t)
	r.fire("pull_request", "d1", prHookBody(12, "acme/web", 7, "open", false, false, "feat/x", "s1", "2026-12-01T10:00:00Z"))
	r.fire("check_suite", "d2", checkSuiteBody(12, "acme/web", "feat/x", "s1", "completed", "failure", 7))
	r.fire("check_suite", "d3", checkSuiteBody(12, "acme/web", "feat/x", "s1", "completed", "success", 7))
	if got, _ := r.row(r.projA, 7); got.Checks != "success" {
		t.Fatalf("checks = %q before the replay", got.Checks)
	}
	r.fire("check_suite", "d2", checkSuiteBody(12, "acme/web", "feat/x", "s1", "completed", "failure", 7)) // GitHub redelivers d2
	if got, _ := r.row(r.projA, 7); got.Checks != "success" {
		t.Fatalf("a replayed delivery was applied again: checks = %q", got.Checks)
	}
	// A check naming two pull requests is one delivery with two claims.
	r.fire("pull_request", "d4", prHookBody(12, "acme/web", 8, "open", false, false, "feat/y", "s1", "2026-12-01T10:00:00Z"))
	r.fire("check_suite", "d5", checkSuiteBody(12, "acme/web", "feat/x", "s1", "completed", "failure", 7, 8))
	for _, n := range []int{7, 8} {
		if got, _ := r.row(r.projA, n); got.Checks != "failure" {
			t.Errorf("pull request %d checks = %q, want failure", n, got.Checks)
		}
	}
}

// Killed by: dropping the updated_at guard from the upsert (the stale open
// event reopens the merged pull request).
func TestGitHubWebhookIgnoresAnOlderPullRequestEvent(t *testing.T) {
	t.Parallel()
	r := newPRRig(t)
	r.fire("pull_request", "d1", prHookBody(12, "acme/web", 7, "closed", true, false, "feat/x", "s2", "2026-12-01T12:00:00Z"))
	r.fire("pull_request", "d2", prHookBody(12, "acme/web", 7, "open", false, true, "feat/x", "s1", "2026-12-01T10:00:00Z")) // arrives late
	got, _ := r.row(r.projA, 7)
	if got.State != "merged" || got.SHA != "s2" || got.Draft {
		t.Fatalf("an older event changed the row: %+v", got)
	}
	// The same second applies: of two events in one second the later delivery wins.
	r.fire("pull_request", "d3", prHookBody(12, "acme/web", 7, "closed", false, false, "feat/x", "s2", "2026-12-01T12:00:00Z"))
	if got, _ := r.row(r.projA, 7); got.State != "closed" {
		t.Fatalf("an event of the same second was refused: %+v", got)
	}
}

// Killed by: matching checks on the pull request number instead of the head
// sha (the old commit's failure marks the new head); dropping the sha reset in
// the upsert (the old commit's success survives a push); aggregating without
// the failure case.
func TestGitHubChecksFollowTheHeadSha(t *testing.T) {
	t.Parallel()
	r := newPRRig(t)
	at := func(m int) string { return fmt.Sprintf("2026-12-01T10:%02d:00Z", m) }
	r.fire("pull_request", "d1", prHookBody(12, "acme/web", 7, "open", false, false, "feat/x", "s1", at(0)))
	r.fire("check_suite", "d2", checkSuiteBody(12, "acme/web", "feat/x", "s1", "in_progress", "", 7))
	if got, _ := r.row(r.projA, 7); got.Checks != "pending" {
		t.Fatalf("running: %q", got.Checks)
	}
	r.fire("check_suite", "d3", checkSuiteBody(12, "acme/web", "feat/x", "s1", "completed", "success", 7))
	if got, _ := r.row(r.projA, 7); got.Checks != "success" {
		t.Fatalf("passed: %q", got.Checks)
	}
	// A push: the new head has no checks yet, and a late failure of the old head does not count.
	r.fire("pull_request", "d4", prHookBody(12, "acme/web", 7, "open", false, false, "feat/x", "s2", at(5)))
	if got, _ := r.row(r.projA, 7); got.Checks != "none" || got.SHA != "s2" {
		t.Fatalf("after a push: %+v", got)
	}
	r.fire("check_suite", "d5", checkSuiteBody(12, "acme/web", "feat/x", "s1", "completed", "failure", 7))
	if got, _ := r.row(r.projA, 7); got.Checks != "none" {
		t.Fatalf("an old head's check marked the new head: %q", got.Checks)
	}
	// Two checks of the new head: one failed and one running is failure; both passed is success.
	r.fire("check_run", "d6", `{"action":"completed","repository":{"id":12,"full_name":"acme/web"},"check_run":{"name":"lint","head_sha":"s2","status":"completed","conclusion":"failure","check_suite":{"head_branch":"feat/x"},"pull_requests":[{"number":7}]}}`)
	r.fire("check_run", "d7", `{"action":"created","repository":{"id":12,"full_name":"acme/web"},"check_run":{"name":"test","head_sha":"s2","status":"in_progress","check_suite":{"head_branch":"feat/x"},"pull_requests":[{"number":7}]}}`)
	if got, _ := r.row(r.projA, 7); got.Checks != "failure" {
		t.Fatalf("one failed, one running: %q", got.Checks)
	}
	r.fire("check_run", "d8", `{"action":"completed","repository":{"id":12,"full_name":"acme/web"},"check_run":{"name":"lint","head_sha":"s2","status":"completed","conclusion":"success","check_suite":{"head_branch":"feat/x"},"pull_requests":[{"number":7}]}}`)
	if got, _ := r.row(r.projA, 7); got.Checks != "pending" {
		t.Fatalf("lint passed, test running: %q", got.Checks)
	}
	// A check that arrived before its pull request counts once the pull request names that head.
	r.fire("check_suite", "d9", checkSuiteBody(12, "acme/web", "feat/z", "s9", "completed", "failure"))
	r.fire("pull_request", "d10", prHookBody(12, "acme/web", 9, "open", false, false, "feat/z", "s9", at(9)))
	if got, _ := r.row(r.projA, 9); got.Checks != "failure" {
		t.Fatalf("an early check was lost: %q", got.Checks)
	}
}

// Killed by: dropping the project from the branch join (project B's session
// on the same branch name shows project A's pull request); dropping the link
// join (an unlinked repository's rows shown); preferring a closed pull request
// to an open one; dropping the reported branch of the query.
func TestSessionShowsOnlyItsOwnProjectsPullRequest(t *testing.T) {
	t.Parallel()
	r := newPRRig(t)
	ctx := context.Background()
	r.fire("pull_request", "d1", prHookBody(12, "acme/web", 7, "open", false, false, "feat/x", "s1", "2026-12-01T10:00:00Z"))
	r.fire("check_suite", "d2", checkSuiteBody(12, "acme/web", "feat/x", "s1", "completed", "success", 7))
	r.branch(r.sessA, "feat/x")
	r.branch(r.sessB, "feat/x") // the same branch name in another project
	got := r.shown(r.sessA)
	if got == nil || got.Number != 7 || got.Repository != "acme/web" || got.State != "open" || got.Checks != "success" || got.Reported {
		t.Fatalf("the session on the branch shows %+v", got)
	}
	if b := r.shown(r.sessB); b != nil {
		t.Fatalf("another project's session shows %+v", b)
	}
	// Project B links the repository later. Its events start from there (there
	// is no backfill), so it still shows nothing, and never project A's row.
	var integ pgtype.UUID
	if err := r.pool.QueryRow(ctx, `SELECT id FROM organization_integrations WHERE organization_id = $1 AND kind = 'github'`, r.org).Scan(&integ); err != nil {
		t.Fatal(err)
	}
	r.link(integ, r.projB, "acme/web", 12)
	if b := r.shown(r.sessB); b != nil {
		t.Fatalf("after linking the repository later, another project's session shows %+v", b)
	}
	if n := r.shown(r.sess); n != nil {
		t.Fatalf("a session on no branch shows %+v", n)
	}
	// An older closed pull request on the same branch loses to the open one.
	r.fire("pull_request", "d3", prHookBody(12, "acme/web", 3, "closed", true, false, "feat/x", "s0", "2026-12-02T10:00:00Z"))
	if got := r.shown(r.sessA); got == nil || got.Number != 7 {
		t.Fatalf("with a newer closed one, shown %+v", got)
	}
	// Unlinking the repository hides it.
	if _, err := r.pool.Exec(ctx, `DELETE FROM project_integration_links WHERE project_id = $1`, r.projA); err != nil {
		t.Fatal(err)
	}
	if got := r.shown(r.sessA); got != nil {
		t.Fatalf("after unlinking, shown %+v", got)
	}
}

// Killed by: dropping the link EXISTS from SetSessionPullRequest (the
// unlinked repository's number is stored); dropping the generation fence;
// dropping the reported branch of ListSessionPullRequests.
func TestReportedPullRequestIsKeptOnlyForALinkedRepository(t *testing.T) {
	t.Parallel()
	r := newPRRig(t)
	ctx := context.Background()
	set := func(session pgtype.UUID, gen int64, repo string, n int32) int64 {
		rows, err := r.q.SetSessionPullRequest(ctx, sqlc.SetSessionPullRequestParams{SessionID: session, Generation: gen, Repository: repo, Number: n})
		if err != nil {
			t.Fatal(err)
		}
		return rows
	}
	gen := func(session pgtype.UUID) int64 {
		s, err := r.q.GetSession(ctx, session)
		if err != nil {
			t.Fatal(err)
		}
		return s.Generation
	}
	if n := set(r.sessA, gen(r.sessA), "acme/api", 5); n != 0 { // project B's repository, not A's
		t.Fatalf("a repository the project does not link was stored (%d rows)", n)
	}
	if n := set(r.sessA, gen(r.sessA)+1, "acme/web", 5); n != 0 {
		t.Fatalf("a superseded run's report was stored (%d rows)", n)
	}
	if got := r.shown(r.sessA); got != nil {
		t.Fatalf("shows %+v with nothing stored", got)
	}
	if n := set(r.sessA, gen(r.sessA), "acme/web", 5); n != 1 {
		t.Fatalf("the linked repository was not stored (%d rows)", n)
	}
	// No webhook yet: the number alone, no state.
	got := r.shown(r.sessA)
	if got == nil || got.Number != 5 || got.State != "" || !got.Reported {
		t.Fatalf("a reported pull request with no webhook shows %+v", got)
	}
	// The webhook fills in the state of the reported one. A pull request found
	// by the session's branch wins over a reported one for another branch (a
	// URL in any tool's output, such as gh pr list), however new the report.
	r.branch(r.sessA, "feat/x")
	r.fire("pull_request", "d1", prHookBody(12, "acme/web", 7, "open", false, false, "feat/x", "s1", "2026-12-01T10:00:00Z"))
	r.fire("pull_request", "d2", prHookBody(12, "acme/web", 5, "closed", true, false, "feat/other", "s0", "2026-12-01T10:00:00Z"))
	got = r.shown(r.sessA)
	if got == nil || got.Number != 7 || got.Reported {
		t.Fatalf("a reported pull request for another branch beat the branch's: %+v", got)
	}
	// With no branch match the reported one shows, with its state.
	r.branch(r.sessA, "feat/none")
	got = r.shown(r.sessA)
	if got == nil || got.Number != 5 || got.State != "merged" || !got.Reported {
		t.Fatalf("the reported pull request with state shows %+v", got)
	}
	// When the reported one is the branch's own, it shows, as reported.
	r.branch(r.sessA, "feat/other")
	got = r.shown(r.sessA)
	if got == nil || got.Number != 5 || !got.Reported {
		t.Fatalf("the reported pull request on its own branch shows %+v", got)
	}
	// A disabled integration shows nothing.
	if _, err := r.pool.Exec(ctx, `UPDATE organization_integrations SET enabled = false WHERE organization_id = $1`, r.org); err != nil {
		t.Fatal(err)
	}
	if got := r.shown(r.sessA); got != nil {
		t.Fatalf("with the integration disabled, shown %+v", got)
	}
	// Another project's session never shows a number it did not report, whatever the repository holds.
	if got := r.shown(r.sessB); got != nil {
		t.Fatalf("another project's session shows %+v", got)
	}
}

// Killed by: dropping the head_repository_id = repository_id term from the
// branch match (the fork's pull request shows); dropping HeadRepositoryID from
// the upsert (the same-repo pull request then reads 0 and never matches).
func TestForkPullRequestIsNeverMatchedByBranch(t *testing.T) {
	t.Parallel()
	r := newPRRig(t)
	r.branch(r.sessA, "main")
	// A fork's pull request whose head branch is called main, and a deleted fork's (no head repo).
	r.fire("pull_request", "d1", prForkBody(12, 777, "acme/web", 3, "main", "s1", "2026-12-01T10:00:00Z"))
	r.fire("pull_request", "d2", prForkBody(12, 0, "acme/web", 4, "main", "s2", "2026-12-01T10:00:00Z"))
	if _, ok := r.row(r.projA, 3); !ok {
		t.Fatal("the fork's pull request was not stored")
	}
	if got := r.shown(r.sessA); got != nil {
		t.Fatalf("a fork's pull request matched the session's branch: %+v", got)
	}
	r.fire("pull_request", "d3", prHookBody(12, "acme/web", 5, "open", false, false, "main", "s3", "2026-12-01T10:00:00Z"))
	if got := r.shown(r.sessA); got == nil || got.Number != 5 {
		t.Fatalf("the same-repository pull request shows %+v", got)
	}
}
