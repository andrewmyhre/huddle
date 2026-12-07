package server

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/andrewmyhre/huddle/db/sqlc"
)

// IMM-2780: change a session's image. memConvDB.ChangeSessionImage has the
// semantics of db/query/sessions.sql ChangeSessionImage: fenced on the
// generation and the image the caller read, only a session with no harness
// is touched, and an audit row is written with the change.

func (m *memConvDB) ChangeSessionImage(_ context.Context, a sqlc.ChangeSessionImageParams) (sqlc.ChangeSessionImageRow, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	c, ok := m.convs[a.ID]
	switch {
	case !ok, c.Generation != a.Generation, c.ImageID != a.OldImageID, c.ImageReference != a.OldImageReference:
		return sqlc.ChangeSessionImageRow{}, pgx.ErrNoRows
	case c.Status != SessionIdle && c.Status != SessionInterrupted && c.Status != SessionStopped:
		return sqlc.ChangeSessionImageRow{}, pgx.ErrNoRows
	}
	c.ImageID, c.ImageReference = a.ImageID, a.ImageReference
	m.convs[a.ID] = c
	m.modelAudits = append(m.modelAudits, sqlc.InsertProjectAuditEventParams{ID: a.AuditID, ProjectID: c.ProjectID, Actor: a.ChangedBy,
		Kind: "session_image", Action: "set", Subject: "session " + uuidString(c.ID) + ": " + a.OldLabel + " to " + a.NewLabel})
	return sqlc.ChangeSessionImageRow(c), nil
}

// changeImage is PUT .../image.
func (r *convImages) changeImage(t *testing.T, id, image string) *httptest.ResponseRecorder {
	t.Helper()
	b, _ := json.Marshal(map[string]string{"image_id": image})
	return r.do(t, http.MethodPut, convPath(ConversationImagePath, r.project, id), string(b))
}

// imageNotices are the image_changed notice texts stored for session id.
func (r *convImages) imageNotices(t *testing.T, id string) []string {
	t.Helper()
	var out []string
	for _, e := range r.eventsAs(t, "", id) {
		if e.Kind != noticeEventKind {
			continue
		}
		b, _ := json.Marshal(e.Event)
		var body map[string]SessionNotice
		if json.Unmarshal(b, &body) == nil && body["notice"].Code == NoticeImageChanged {
			out = append(out, body["notice"].Text)
		}
	}
	return out
}

func (r *convImages) imageAudits() []string {
	r.db.mu.Lock()
	defer r.db.mu.Unlock()
	var out []string
	for _, a := range r.db.modelAudits {
		if a.Kind == "session_image" {
			out = append(out, a.Actor+"|"+a.Action+"|"+a.Subject)
		}
	}
	return out
}

// TestChangeImageRestartsARunningSessionWithItsHistory: a session with a
// harness up is stopped and reopened by the change; the relaunch carries
// the same SDK session id (the transcript the harness resumes) on the new
// image's reference, the permission mode is kept by the recorded end_reason,
// and the change is audited and noticed.
func TestChangeImageRestartsARunningSessionWithItsHistory(t *testing.T) {
	t.Parallel()
	rig := newConvImages(t)
	python, ruby := rig.img.seedImage(t, "python"), rig.img.seedImage(t, "ruby")
	rig.allow(t, python)
	rig.allow(t, ruby)
	pythonRef, rubyRef := testImagePrefix+"python"+testDigest, testImagePrefix+"ruby"+testDigest

	code, c, body := rig.createWith(t, map[string]any{"image_id": python})
	if *code != http.StatusCreated {
		t.Fatalf("create = %d: %s", *code, body)
	}
	rig.waitTurns(t, c.ID, 1)
	first := rig.launcher.all()[0]
	if first.spec.Image != pythonRef {
		t.Fatalf("first launch image %q, want %q", first.spec.Image, pythonRef)
	}

	rec := rig.changeImage(t, c.ID, ruby)
	if rec.Code != http.StatusOK {
		t.Fatalf("change = %d: %s", rec.Code, rec.Body)
	}
	var out ConversationOutput
	if err := json.Unmarshal(rec.Body.Bytes(), &out.Body); err != nil {
		t.Fatal(err)
	}
	if got := out.Body.Conversation; got.ImageID == nil || *got.ImageID != ruby || got.ImageReference != rubyRef || got.Status != SessionIdle {
		t.Fatalf("answered image %v %q status %q, want ruby idle", got.ImageID, got.ImageReference, got.Status)
	}
	if rig.api.runner.activeSession(c.ID) != nil {
		t.Fatal("a run is still active after the change")
	}
	first.mu.Lock()
	stops := first.stops
	first.mu.Unlock()
	if stops == 0 {
		t.Error("the first harness was not stopped")
	}
	if row := rig.storedRow(c.ID); uuidString(row.ImageID) != ruby || row.ImageReference != rubyRef || keepsPermissionMode(row.Summary) != SessionEndRestart {
		t.Fatalf("stored image %s %q summary %s, want ruby with end_reason restart", uuidString(row.ImageID), row.ImageReference, row.Summary)
	}
	if n := len(rig.launcher.all()); n != 1 {
		t.Fatalf("%d harnesses after the change, want the launch left to the next message", n)
	}

	// The next message relaunches on the new image and the same SDK session.
	if rec := rig.send(t, c.ID, "what is my name?"); rec.Code != http.StatusAccepted {
		t.Fatalf("send = %d: %s", rec.Code, rec.Body)
	}
	rig.waitTurns(t, c.ID, 2)
	second := rig.launcher.all()[1]
	if second.spec.Image != rubyRef {
		t.Errorf("relaunch image %q, want %q", second.spec.Image, rubyRef)
	}
	if a, b := first.spec.Env[SessionIDEnv], second.spec.Env[SessionIDEnv]; a == "" || a != b {
		t.Errorf("SDK session id %q then %q: the relaunch must resume the same one", a, b)
	}
	if second.spec.SessionID != first.spec.SessionID || second.spec.SessionID != c.ID {
		t.Errorf("spec session ids %q then %q, want %q both times", first.spec.SessionID, second.spec.SessionID, c.ID)
	}

	audits := rig.imageAudits()
	if len(audits) != 1 || !strings.HasPrefix(audits[0], testSub+"|set|session "+c.ID+": ") || !strings.HasSuffix(audits[0], ": "+tag("python")+" to "+tag("ruby")) {
		t.Fatalf("audit rows = %v", audits)
	}
	notices := rig.imageNotices(t, c.ID)
	if len(notices) != 1 || notices[0] != "Image changed from "+tag("python")+" to "+tag("ruby") {
		t.Errorf("notice = %q", notices[0])
	}
}

// TestChangeImageOfAStoppedSessionOnlyStoresIt: a stopped session stays
// stopped and launches nothing; the image applies when it is resumed, on the
// same session id.
func TestChangeImageOfAStoppedSessionOnlyStoresIt(t *testing.T) {
	t.Parallel()
	rig := newConvImages(t)
	python := rig.img.seedImage(t, "python")
	rig.allow(t, python)
	c := rig.create(t, "hi")
	rig.waitTurns(t, c.ID, 1)
	first := rig.launcher.all()[0]
	if rec := rig.stopConv(t, c.ID); rec.Code != http.StatusOK {
		t.Fatalf("stop = %d", rec.Code)
	}
	if rec := rig.changeImage(t, c.ID, python); rec.Code != http.StatusOK {
		t.Fatalf("change = %d: %s", rec.Code, rec.Body)
	}
	row := rig.storedRow(c.ID)
	if row.Status != SessionStopped || uuidString(row.ImageID) != python || row.ImageReference != testImagePrefix+"python"+testDigest {
		t.Fatalf("stored %q on %s %q, want stopped on python", row.Status, uuidString(row.ImageID), row.ImageReference)
	}
	if n := len(rig.launcher.all()); n != 1 {
		t.Fatalf("%d harnesses, want none launched by the change", n)
	}
	if rec := rig.resumeConv(t, c.ID); rec.Code != http.StatusOK {
		t.Fatalf("resume = %d: %s", rec.Code, rec.Body)
	}
	if rec := rig.send(t, c.ID, "again"); rec.Code != http.StatusAccepted {
		t.Fatalf("send = %d: %s", rec.Code, rec.Body)
	}
	rig.waitTurns(t, c.ID, 2)
	second := rig.launcher.all()[1]
	if second.spec.Image != testImagePrefix+"python"+testDigest {
		t.Errorf("resumed on %q, want python", second.spec.Image)
	}
	if second.spec.Env[SessionIDEnv] != first.spec.Env[SessionIDEnv] || second.spec.SessionID != c.ID {
		t.Errorf("resume session ids %q / %q, want the first launch's %q", second.spec.Env[SessionIDEnv], second.spec.SessionID, first.spec.Env[SessionIDEnv])
	}
	if a := rig.imageAudits(); len(a) != 1 || !strings.HasSuffix(a[0], ": stock to "+tag("python")) {
		t.Errorf("audit rows = %v, want one stock to python", a)
	}
	if n := rig.imageNotices(t, c.ID); len(n) != 1 || n[0] != "Image changed from stock to "+tag("python") {
		t.Errorf("notices = %v", n)
	}
}

// TestChangeImageToTheStockImageFollowsTheDeploy: changing back to the stock
// image stores the stock id, and each launch runs the deploy's current stock
// image, not a pinned one.
func TestChangeImageToTheStockImageFollowsTheDeploy(t *testing.T) {
	t.Parallel()
	rig := newConvImages(t)
	python := rig.img.seedImage(t, "python")
	rig.allow(t, python)
	code, c, body := rig.createWith(t, map[string]any{"image_id": python})
	if *code != http.StatusCreated {
		t.Fatalf("create = %d: %s", *code, body)
	}
	rig.waitTurns(t, c.ID, 1)
	if rec := rig.changeImage(t, c.ID, StockImageID); rec.Code != http.StatusOK {
		t.Fatalf("change to stock = %d: %s", rec.Code, rec.Body)
	}
	if row := rig.storedRow(c.ID); uuidString(row.ImageID) != StockImageID {
		t.Fatalf("stored image %s, want the stock id", uuidString(row.ImageID))
	}
	if rec := rig.send(t, c.ID, "again"); rec.Code != http.StatusAccepted {
		t.Fatalf("send = %d: %s", rec.Code, rec.Body)
	}
	rig.waitTurns(t, c.ID, 2)
	if got := rig.launcher.all()[1].spec.Image; got != stockPlanImage {
		t.Errorf("relaunch image %q, want the deploy's %q", got, stockPlanImage)
	}
	if n := rig.imageNotices(t, c.ID); len(n) != 1 || n[0] != "Image changed from "+tag("python")+" to stock" {
		t.Errorf("notices = %v", n)
	}
}

// TestChangeImageRefusals: an image the project does not allow, one the
// catalog no longer has, an empty id or an unknown one is 422 and leaves a
// running session running; the rights are Stop's; a repeat changes and
// audits nothing; a single-reply or failed session is 409.
func TestChangeImageRefusals(t *testing.T) {
	t.Parallel()
	rig := newConvImages(t)
	python, ruby, gone := rig.img.seedImage(t, "python"), rig.img.seedImage(t, "ruby"), rig.img.seedImage(t, "gone")
	rig.allow(t, python)
	rig.allow(t, gone)
	code, c, body := rig.createWith(t, map[string]any{"image_id": python})
	if *code != http.StatusCreated {
		t.Fatalf("create = %d: %s", *code, body)
	}
	rig.waitTurns(t, c.ID, 1)
	intact := func(what string) {
		t.Helper()
		if row := rig.storedRow(c.ID); rig.api.runner.activeSession(c.ID) == nil || uuidString(row.ImageID) != python || len(rig.imageAudits()) != 0 {
			t.Fatalf("%s: a refused change stopped, changed or audited the session", what)
		}
	}

	// ruby is in the catalog and was never allowed in the project.
	if rec := rig.changeImage(t, c.ID, ruby); rec.Code != http.StatusUnprocessableEntity || !strings.Contains(rec.Body.String(), "does not allow that harness image") {
		t.Errorf("not allowed = %d: %s, want 422", rec.Code, rec.Body)
	}
	intact("not allowed")
	// Removed from the project, then deleted from the catalog.
	if _, err := rig.img.api.Remove(rig.sctx, &ProjectImageInput{ProjectID: rig.project, ImageID: gone}); err != nil {
		t.Fatal(err)
	}
	if _, err := rig.img.api.Delete(rig.sctx, &HarnessImageIDInput{ImageID: gone}); err != nil {
		t.Fatal(err)
	}
	if rec := rig.changeImage(t, c.ID, gone); rec.Code != http.StatusUnprocessableEntity {
		t.Errorf("revoked = %d: %s, want 422", rec.Code, rec.Body)
	}
	intact("revoked")
	if rec := rig.changeImage(t, c.ID, "00000000-0000-4000-8000-0000000000aa"); rec.Code != http.StatusUnprocessableEntity {
		t.Errorf("unknown = %d: %s, want 422", rec.Code, rec.Body)
	}
	for _, blank := range []string{"", "   "} {
		if rec := rig.changeImage(t, c.ID, blank); rec.Code != http.StatusUnprocessableEntity {
			t.Errorf("blank %q = %d: %s, want 422", blank, rec.Code, rec.Body)
		}
	}
	intact("unknown and empty")

	// A repeat of the image it has: 200, no restart, no audit row.
	if rec := rig.changeImage(t, c.ID, python); rec.Code != http.StatusOK {
		t.Fatalf("repeat = %d: %s", rec.Code, rec.Body)
	}
	intact("repeat")

	// The rights are Stop's: AgentMessages: Create.
	rig.authz.set(grantsIn(rig.project, convCreate, convRead, msgRead))
	if rec := rig.changeImage(t, c.ID, StockImageID); rec.Code != http.StatusForbidden {
		t.Fatalf("without AgentMessages: Create = %d, want 403", rec.Code)
	}
	rig.authz.set(grantsIn(rig.project, convCreate, convRead, msgCreate, msgRead))
	intact("forbidden")

	// Single-reply: 409, left running.
	rig.db.mu.Lock()
	row := rig.db.convs[mustUUID(t, c.ID)]
	row.SingleReply = true
	rig.db.convs[row.ID] = row
	rig.db.mu.Unlock()
	if rec := rig.changeImage(t, c.ID, StockImageID); rec.Code != http.StatusConflict {
		t.Fatalf("single-reply = %d, want 409", rec.Code)
	}
	intact("single-reply")
	rig.db.mu.Lock()
	row.SingleReply = false
	rig.db.convs[row.ID] = row
	rig.db.mu.Unlock()

	// Failed (no harness left): 409, unchanged.
	f := rig.create(t, "second")
	rig.waitTurns(t, f.ID, 1)
	rig.endIdle(t, f.ID, 0)
	rig.db.mu.Lock()
	fr := rig.db.convs[mustUUID(t, f.ID)]
	fr.Status = "failed"
	rig.db.convs[fr.ID] = fr
	rig.db.mu.Unlock()
	if rec := rig.changeImage(t, f.ID, python); rec.Code != http.StatusConflict {
		t.Fatalf("failed session = %d, want 409: %s", rec.Code, rec.Body)
	}
	if got := rig.storedRow(f.ID); uuidString(got.ImageID) != StockImageID {
		t.Fatalf("a refused change moved the image to %s", uuidString(got.ImageID))
	}
}

// TestChangeImageRepinsToTheCatalogsCurrentReference: the stored reference is
// the catalog's current one, so choosing the image a session already has
// after its row was edited adopts the new reference.
func TestChangeImageRepinsToTheCatalogsCurrentReference(t *testing.T) {
	t.Parallel()
	rig := newConvImages(t)
	python := rig.img.seedImage(t, "python")
	rig.allow(t, python)
	code, c, body := rig.createWith(t, map[string]any{"image_id": python})
	if *code != http.StatusCreated {
		t.Fatalf("create = %d: %s", *code, body)
	}
	rig.waitTurns(t, c.ID, 1)
	rig.endIdle(t, c.ID, 0)
	moved := testImagePrefix + "python@sha256:" + strings.Repeat("f", 64)
	patch := &PatchHarnessImageInput{ImageID: python}
	patch.Body.Reference.Sent, patch.Body.Reference.Value = true, moved
	if _, err := rig.img.api.Patch(rig.sctx, patch); err != nil {
		t.Fatal(err)
	}
	if rec := rig.changeImage(t, c.ID, python); rec.Code != http.StatusOK {
		t.Fatalf("change = %d: %s", rec.Code, rec.Body)
	}
	if row := rig.storedRow(c.ID); row.ImageReference != moved {
		t.Fatalf("stored reference %q, want the catalog's current %q", row.ImageReference, moved)
	}
}

// TestChangeImageFenceRefusesAMovedRow: the write is fenced on the image and
// generation that were read, and only a session with no harness is touched.
func TestChangeImageFenceRefusesAMovedRow(t *testing.T) {
	t.Parallel()
	rig := newConvImages(t)
	c := rig.create(t, "hi")
	rig.waitTurns(t, c.ID, 1)
	rig.endIdle(t, c.ID, 0)
	cur := rig.storedRow(c.ID)
	p := sqlc.ChangeSessionImageParams{ImageID: mustUUID(t, "00000000-0000-4000-8000-0000000000bb"), ImageReference: "x", ID: cur.ID,
		Generation: cur.Generation, OldImageID: cur.ImageID, OldImageReference: cur.ImageReference, ChangedBy: "x", OldLabel: "x", NewLabel: "y"}
	stale := p
	stale.Generation++
	if _, err := rig.db.ChangeSessionImage(context.Background(), stale); err != pgx.ErrNoRows {
		t.Errorf("stale generation = %v, want no rows", err)
	}
	moved := p
	moved.OldImageReference = "elsewhere"
	if _, err := rig.db.ChangeSessionImage(context.Background(), moved); err != pgx.ErrNoRows {
		t.Errorf("moved image = %v, want no rows", err)
	}
	if got := rig.storedRow(c.ID); got.ImageReference != cur.ImageReference {
		t.Fatalf("a fenced write changed the reference to %q", got.ImageReference)
	}
}

// TestChangeImageToTheStockImageItAlreadyRunsChangesNothing: a stock session's
// stored reference is stale by design (every launch runs the deploy's), so
// choosing stock again is a repeat, not a re-pin that writes and audits.
func TestChangeImageToTheStockImageItAlreadyRunsChangesNothing(t *testing.T) {
	t.Parallel()
	rig := newConvImages(t)
	c := rig.create(t, "hi")
	rig.waitTurns(t, c.ID, 1)
	rig.endIdle(t, c.ID, 0)
	rig.db.mu.Lock()
	row := rig.db.convs[mustUUID(t, c.ID)]
	row.ImageReference = "registry.invalid/harness:older-deploy"
	rig.db.convs[row.ID] = row
	rig.db.mu.Unlock()
	if rec := rig.changeImage(t, c.ID, StockImageID); rec.Code != http.StatusOK {
		t.Fatalf("change to stock = %d: %s", rec.Code, rec.Body)
	}
	if got := rig.storedRow(c.ID).ImageReference; got != "registry.invalid/harness:older-deploy" || len(rig.imageAudits()) != 0 {
		t.Fatalf("a stock repeat wrote %q or audited %v", got, rig.imageAudits())
	}
}

// TestChangeImageOfASessionWithNoImageToStockIsARepeat: a session stored
// before images could be chosen (no image_id) runs stock, so choosing stock
// changes nothing and audits nothing.
func TestChangeImageOfASessionWithNoImageToStockIsARepeat(t *testing.T) {
	t.Parallel()
	rig := newConvImages(t)
	c := rig.create(t, "hi")
	rig.waitTurns(t, c.ID, 1)
	rig.endIdle(t, c.ID, 0)
	rig.db.mu.Lock()
	row := rig.db.convs[mustUUID(t, c.ID)]
	row.ImageID, row.ImageReference = pgtype.UUID{}, ""
	rig.db.convs[row.ID] = row
	rig.db.mu.Unlock()
	if rec := rig.changeImage(t, c.ID, StockImageID); rec.Code != http.StatusOK {
		t.Fatalf("change = %d: %s", rec.Code, rec.Body)
	}
	if got := rig.storedRow(c.ID); got.ImageID.Valid || len(rig.imageAudits()) != 0 {
		t.Fatalf("a repeat wrote image %v or audited %v", got.ImageID, rig.imageAudits())
	}
}
