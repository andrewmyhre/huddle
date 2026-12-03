package server

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgtype"
	"go.uber.org/zap"

	"github.com/andrewmyhre/huddle/db/sqlc"
	"github.com/andrewmyhre/huddle/harness/runtime"
)

// A session's harness image (IMM-2483, epic IMM-2481): a create runs
// the image it chose, one the project allows, or the project's default; the
// image and the reference it launched with are stored on the session,
// and every resume runs that reference again, even once the image is
// removed from the project or its catalog reference changes. The stock
// image follows the deploy. A launch that never says Hello leaves a notice
// naming the image and why.

// stockPlanImage is the image the session rig's plan gives, as the
// deploy's HUDDLE_LAB_CLAUDE_IMAGE does in production.
const stockPlanImage = "registry.invalid/harness:1"

// convImages is a session rig whose creates resolve images through a
// real HarnessImageAPI over the image rig's in-memory store, holding the
// session rig's two projects with the stock image as their default,
// as migration 000012 and CreateProject leave every project.
type convImages struct {
	*convAPIRig
	img  *imageRig
	sctx context.Context
}

func newConvImages(t *testing.T) *convImages {
	t.Helper()
	rig := newConvAPIRig(t, nil)
	img := newImageRig(t, testImagePrefix)
	var stock pgtype.UUID
	if err := stock.Scan(StockImageID); err != nil {
		t.Fatal(err)
	}
	now := pgtype.Timestamptz{Time: time.Now(), Valid: true}
	img.store.mu.Lock()
	for _, p := range []string{rig.project, rig.other} {
		id := mustUUID(t, p)
		img.store.projects[id] = sqlc.Project{ID: id}
		img.store.state.allowed = append(img.store.state.allowed, sqlc.ProjectImage{ProjectID: id, ImageID: stock, IsDefault: true, CreatedBy: "system", CreatedAt: now})
	}
	img.store.mu.Unlock()
	rig.api.WithImages(img.api.LaunchImage, img.api.InCatalog, img.api.StockReference())
	return &convImages{convAPIRig: rig, img: img, sctx: noteRequestSession(context.Background(), &Session{UserID: testSub})}
}

// allow allows image in the rig's project.
func (r *convImages) allow(t *testing.T, image string) {
	t.Helper()
	in := &AllowProjectImageInput{ProjectID: r.project}
	in.Body.ImageID = image
	if _, err := r.img.api.Allow(r.sctx, in); err != nil {
		t.Fatalf("allow %s: %v", image, err)
	}
}

// createImage creates a session in the rig's project with body's
// fields over createBody's, and answers the response.
func (r *convImages) createWith(t *testing.T, extra map[string]any) (*int, Conversation, string) {
	t.Helper()
	var b map[string]any
	if err := json.Unmarshal([]byte(createBody(r.provider, "claude-test", "hi")), &b); err != nil {
		t.Fatal(err)
	}
	for k, v := range extra {
		b[k] = v
	}
	rec := r.do(t, http.MethodPost, convPath(ConversationsPath, r.project, ""), jsonBody(b))
	var out ConversationCreatedOutput
	if rec.Code == http.StatusCreated {
		if err := json.Unmarshal(rec.Body.Bytes(), &out.Body); err != nil {
			t.Fatal(err)
		}
	}
	code := rec.Code
	return &code, out.Body.Conversation, rec.Body.String()
}

// TestSessionImageIsStickyAcrossResumes: a create with an allowed
// image launches it and stores its id and reference; after the Admin
// points the catalog row at another digest and the project removes the
// image, a resume still runs the reference the session started with,
// while a new session choosing the image is refused 422.
func TestSessionImageIsStickyAcrossResumes(t *testing.T) {
	t.Parallel()
	rig := newConvImages(t)
	first := testImagePrefix + "python" + testDigest
	python := rig.img.seedImage(t, "python")
	rig.allow(t, python)

	code, c, body := rig.createWith(t, map[string]any{"image_id": python})
	if *code != http.StatusCreated {
		t.Fatalf("create with python = %d: %s", *code, body)
	}
	if c.ImageID == nil || *c.ImageID != python || c.ImageReference != first {
		t.Errorf("created image = %v %q, want %s %q", c.ImageID, c.ImageReference, python, first)
	}
	rig.waitTurns(t, c.ID, 1)
	if got := rig.launcher.all()[0].spec.Image; got != first {
		t.Fatalf("first launch image = %q, want %q", got, first)
	}

	// The catalog row moves to another digest, and the project removes it.
	patch := &PatchHarnessImageInput{ImageID: python}
	patch.Body.Reference.Sent, patch.Body.Reference.Value = true, testImagePrefix+"python@sha256:"+strings.Repeat("f", 64)
	if _, err := rig.img.api.Patch(rig.sctx, patch); err != nil {
		t.Fatal(err)
	}
	if _, err := rig.img.api.Remove(rig.sctx, &ProjectImageInput{ProjectID: rig.project, ImageID: python}); err != nil {
		t.Fatal(err)
	}

	rig.endIdle(t, c.ID, 0)
	if rec := rig.send(t, c.ID, "again"); rec.Code != http.StatusAccepted {
		t.Fatalf("resume = %d: %s", rec.Code, rec.Body)
	}
	rig.waitTurns(t, c.ID, 2)
	if got := rig.launcher.all()[1].spec.Image; got != first {
		t.Errorf("resume image = %q, want the first launch's %q", got, first)
	}
	if got := rig.get(t, c.ID).Body.Conversation; got.ImageID == nil || *got.ImageID != python || got.ImageReference != first {
		t.Errorf("read image = %v %q, want %s %q", got.ImageID, got.ImageReference, python, first)
	}

	// A new session cannot choose it any more.
	code, _, body = rig.createWith(t, map[string]any{"image_id": python})
	if *code != http.StatusUnprocessableEntity || !strings.Contains(body, "body.image_id") || !strings.Contains(body, "does not allow that harness image") {
		t.Errorf("create with a removed image = %d: %s; want 422 naming body.image_id", *code, body)
	}
	if n := len(rig.launcher.all()); n != 2 {
		t.Errorf("%d launches after the refusal, want 2", n)
	}
}

// TestSessionImageDefaultAndStock: a create that chooses nothing runs
// the project's default, stock until a manager changes it and the default
// image after; a stock session stores the stock id and the reference
// it launched with, and every launch runs the deploy's stock image, so a
// resume after a deploy runs the new one. An image of another project, or
// none of the catalog's, is refused.
func TestSessionImageDefaultAndStock(t *testing.T) {
	t.Parallel()
	rig := newConvImages(t)
	plan := rig.api.plan
	deployed := stockPlanImage
	rig.api.plan = func(ctx context.Context, org pgtype.UUID, c LabConfig) (labPlan, error) {
		p, err := plan(ctx, org, c)
		p.harness.Image = deployed
		return p, err
	}

	code, c, body := rig.createWith(t, nil)
	if *code != http.StatusCreated {
		t.Fatalf("create = %d: %s", *code, body)
	}
	if c.ImageID == nil || *c.ImageID != StockImageID || c.ImageReference != testStockImage {
		t.Errorf("default image = %v %q, want stock %q", c.ImageID, c.ImageReference, testStockImage)
	}
	rig.waitTurns(t, c.ID, 1)
	if got := rig.launcher.all()[0].spec.Image; got != stockPlanImage {
		t.Errorf("stock launch image = %q, want the deploy's %q", got, stockPlanImage)
	}
	// A deploy moves the stock image; the resume runs the new one.
	deployed = "registry.invalid/harness:2"
	rig.endIdle(t, c.ID, 0)
	if rec := rig.send(t, c.ID, "again"); rec.Code != http.StatusAccepted {
		t.Fatalf("resume = %d: %s", rec.Code, rec.Body)
	}
	rig.waitTurns(t, c.ID, 2)
	if got := rig.launcher.all()[1].spec.Image; got != deployed {
		t.Errorf("stock resume image = %q, want the new deploy's %q", got, deployed)
	}
	// And it reports the stock image's current reference, not the one
	// stored at create.
	rig.api.stockImage = deployed
	if got := rig.get(t, c.ID).Body.Conversation.ImageReference; got != deployed {
		t.Errorf("stock image_reference after the deploy = %q, want %q", got, deployed)
	}

	// A manager makes python the default: a create choosing nothing runs it.
	python := rig.img.seedImage(t, "python")
	rig.allow(t, python)
	def := &SetProjectDefaultImageInput{ProjectID: rig.project}
	def.Body.ImageID = python
	if _, err := rig.img.api.SetDefault(rig.sctx, def); err != nil {
		t.Fatal(err)
	}
	code, c, body = rig.createWith(t, map[string]any{"image_id": ""})
	if *code != http.StatusCreated || c.ImageID == nil || *c.ImageID != python {
		t.Fatalf("create on the new default = %d %v: %s", *code, c.ImageID, body)
	}
	rig.waitTurns(t, c.ID, 1)
	if got := rig.launcher.all()[2].spec.Image; got != testImagePrefix+"python"+testDigest {
		t.Errorf("default launch image = %q", got)
	}
	// An id in capitals names the same image.
	code, c, body = rig.createWith(t, map[string]any{"image_id": strings.ToUpper(python)})
	if *code != http.StatusCreated || c.ImageID == nil || *c.ImageID != python {
		t.Fatalf("create with the id in capitals = %d %v: %s", *code, c.ImageID, body)
	}
	// And the stock image, still allowed, can be chosen by id.
	code, c, body = rig.createWith(t, map[string]any{"image_id": StockImageID})
	if *code != http.StatusCreated || c.ImageID == nil || *c.ImageID != StockImageID {
		t.Fatalf("create on stock = %d %v: %s", *code, c.ImageID, body)
	}

	// Another project's image, and one the catalog does not have.
	media := rig.img.seedImage(t, "media")
	in := &AllowProjectImageInput{ProjectID: rig.other}
	in.Body.ImageID = media
	if _, err := rig.img.api.Allow(rig.sctx, in); err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{media, "aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaaa"} {
		if code, _, body := rig.createWith(t, map[string]any{"image_id": id}); *code != http.StatusUnprocessableEntity || !strings.Contains(body, "body.image_id") {
			t.Errorf("create with %s = %d: %s; want 422", id, *code, body)
		}
	}
	if code, _, body := rig.createWith(t, map[string]any{"image_id": "python"}); *code != http.StatusUnprocessableEntity {
		t.Errorf("create with a non-uuid image_id = %d: %s; want 422", *code, body)
	}
}

// TestSessionImageByProjectToken: a project token (Agent Client,
// over the real role table) holds no ProjectImages, and still starts a
// session on an image the project allows: the project's list of
// allowed images is the gate, not the reading of it.
func TestSessionImageByProjectToken(t *testing.T) {
	t.Parallel()
	rig := newConvImages(t)
	python := rig.img.seedImage(t, "python")
	rig.allow(t, python)
	auth := "Bearer " + rig.mint(t, rig.project, "ci")
	var b map[string]any
	_ = json.Unmarshal([]byte(createBody(rig.provider, "claude-test", "hi")), &b)
	b["image_id"] = python
	rec := rig.doBearer(t, auth, false, http.MethodPost, convPath(ConversationsPath, rig.project, ""), jsonBody(b))
	if rec.Code != http.StatusCreated {
		t.Fatalf("token create = %d: %s", rec.Code, rec.Body)
	}
	var out ConversationCreatedOutput
	if err := json.Unmarshal(rec.Body.Bytes(), &out.Body); err != nil {
		t.Fatal(err)
	}
	rig.waitTurns(t, out.Body.Conversation.ID, 1)
	if got := rig.launcher.all()[0].spec.Image; got != testImagePrefix+"python"+testDigest {
		t.Errorf("token launch image = %q", got)
	}
}

// TestSessionImageWithoutCatalog: a server with no image catalog
// runs stock and stores no image; naming one is 422; and a catalog read
// that fails refuses the create (503) before anything is stored.
func TestSessionImageWithoutCatalog(t *testing.T) {
	t.Parallel()
	rig := newConvAPIRig(t, nil)
	c := rig.create(t, "hi")
	if c.ImageID != nil || c.ImageReference != "" {
		t.Errorf("image without a catalog = %v %q, want none", c.ImageID, c.ImageReference)
	}
	rig.waitTurns(t, c.ID, 1)
	if got := rig.launcher.all()[0].spec.Image; got != stockPlanImage {
		t.Errorf("launch image = %q, want %q", got, stockPlanImage)
	}
	var b map[string]any
	_ = json.Unmarshal([]byte(createBody(rig.provider, "claude-test", "hi")), &b)
	b["image_id"] = StockImageID
	if rec := rig.do(t, http.MethodPost, convPath(ConversationsPath, rig.project, ""), jsonBody(b)); rec.Code != http.StatusUnprocessableEntity || !strings.Contains(rec.Body.String(), "body.image_id") {
		t.Errorf("image_id without a catalog = %d: %s; want 422", rec.Code, rec.Body)
	}

	rig.api.WithImages(func(context.Context, pgtype.UUID, string) (LaunchedImage, error) {
		return LaunchedImage{}, errors.New("connection refused")
	}, nil, "")
	before := len(rig.db.convs)
	if rec := rig.do(t, http.MethodPost, convPath(ConversationsPath, rig.project, ""), createBody(rig.provider, "claude-test", "hi")); rec.Code != http.StatusServiceUnavailable {
		t.Errorf("create with the images unreadable = %d: %s; want 503", rec.Code, rec.Body)
	}
	// And a project with no default (ErrImageNotAllowed with none chosen).
	rig.api.WithImages(func(context.Context, pgtype.UUID, string) (LaunchedImage, error) {
		return LaunchedImage{}, ErrImageNotAllowed
	}, nil, "")
	if rec := rig.do(t, http.MethodPost, convPath(ConversationsPath, rig.project, ""), createBody(rig.provider, "claude-test", "hi")); rec.Code != http.StatusUnprocessableEntity || !strings.Contains(rec.Body.String(), "no default harness image") {
		t.Errorf("create with no default image = %d: %s; want 422", rec.Code, rec.Body)
	}
	rig.db.mu.Lock()
	after := len(rig.db.convs)
	rig.db.mu.Unlock()
	if after != before {
		t.Errorf("refused creates stored %d sessions", after-before)
	}
}

// TestSessionImageInIdempotencyDigest: image_id is part of a keyed
// create's request, so the same key with another image is 422; a create
// that sends none hashes as it did before the field existed, so a key
// stored then still replays.
func TestSessionImageInIdempotencyDigest(t *testing.T) {
	t.Parallel()
	in := &CreateConversationInput{}
	in.Body.Message, in.Body.ProviderID, in.Body.Model = "hi", "p", "m"
	// The digest as createDigest built it before IMM-2483.
	d := newRequestDigest("create")
	d.field("created_by", testSub)
	d.field("message", "hi")
	d.field("harness", LabHarnessClaude)
	d.field("provider_id", "p")
	d.field("model", "m")
	d.field("title", "")
	d.flag("single_reply", false)
	d.flag("unattended", false)
	d.field("output_schema", canonicalSchema(nil))
	d.temperature(nil)
	d.attachments(nil)
	if got, want := createDigest(testSub, LabHarnessClaude, in), d.sum(); string(got) != string(want) {
		t.Error("a create without image_id hashes differently from before the field existed")
	}
	in.Body.ImageID = StockImageID
	withImage := createDigest(testSub, LabHarnessClaude, in)
	in.Body.ImageID = "aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaaa"
	if string(withImage) == string(createDigest(testSub, LabHarnessClaude, in)) || string(withImage) == string(d.sum()) {
		t.Error("image_id does not change a create's digest")
	}

	rig := newConvImages(t)
	python := rig.img.seedImage(t, "python")
	rig.allow(t, python)
	code, c, body := rig.createWith(t, map[string]any{"idempotency_key": "k1", "image_id": python})
	if *code != http.StatusCreated {
		t.Fatalf("keyed create = %d: %s", *code, body)
	}
	if c.ImageID == nil || *c.ImageID != python {
		t.Errorf("keyed create's image = %v, want %s", c.ImageID, python)
	}
	if code, _, body := rig.createWith(t, map[string]any{"idempotency_key": "k1", "image_id": StockImageID}); *code != http.StatusUnprocessableEntity {
		t.Errorf("same key, another image = %d: %s; want 422", *code, body)
	}
}

// TestSessionLaunchFailureNotice: a launch whose harness ends before
// Hello, as a pod whose image will not pull ends at the start deadline,
// leaves a launch_failed notice naming the image and the driver's reason,
// and the reason on the summary; so does a launch the driver refuses. A
// person stopping it before Hello leaves none.
func TestSessionLaunchFailureNotice(t *testing.T) {
	t.Parallel()
	const pull = "kube: harness pod did not start in time: not running after 2m0s: image pull: ErrImagePull: manifest unknown"
	rig := newConvImages(t)
	rig.launcher.noHello = true
	python := rig.img.seedImage(t, "python")
	rig.allow(t, python)
	ref := testImagePrefix + "python" + testDigest

	code, c, body := rig.createWith(t, map[string]any{"image_id": python})
	if *code != http.StatusCreated {
		t.Fatalf("create = %d: %s", *code, body)
	}
	waitUntil(t, "launched", func() bool { return len(rig.launcher.all()) == 1 })
	s := rig.launcher.all()[0]
	s.mu.Lock()
	s.exitErr = errors.New(pull)
	s.mu.Unlock()
	s.end(nil)
	waitUntil(t, "session ended", func() bool { return rig.api.runner.activeSession(c.ID) == nil })
	got := rig.get(t, c.ID).Body.Conversation
	if got.Status != SessionFailed {
		t.Errorf("status = %q, want failed", got.Status)
	}
	if got.Summary == nil || !strings.Contains(strings.Join(got.Summary.Errors, "|"), "ErrImagePull") {
		t.Errorf("summary = %+v, want the pull error", got.Summary)
	}
	notices := ofKind(rig.eventsAs(t, "", c.ID), noticeEventKind)
	if len(notices) != 1 || !strings.Contains(notices[0], `"code":"launch_failed"`) || !strings.Contains(notices[0], ref) || !strings.Contains(notices[0], "ErrImagePull: manifest unknown") {
		t.Fatalf("notices = %v, want one launch_failed naming %s and the pull error", notices, ref)
	}

	// The driver refuses the launch outright.
	rig.launcher.mu.Lock()
	rig.launcher.err = errors.New("kube: image is not a catalog image")
	rig.launcher.mu.Unlock()
	code, c, body = rig.createWith(t, map[string]any{"image_id": python})
	if *code != http.StatusCreated {
		t.Fatalf("create = %d: %s", *code, body)
	}
	waitUntil(t, "session ended", func() bool { return rig.api.runner.activeSession(c.ID) == nil })
	notices = ofKind(rig.eventsAs(t, "", c.ID), noticeEventKind)
	if len(notices) != 1 || !strings.Contains(notices[0], `"code":"launch_failed"`) || !strings.Contains(notices[0], "not a catalog image") {
		t.Errorf("refused launch notices = %v", notices)
	}

	// A person stops it before Hello: no notice.
	rig.launcher.mu.Lock()
	rig.launcher.err = nil
	rig.launcher.mu.Unlock()
	code, c, body = rig.createWith(t, nil)
	if *code != http.StatusCreated {
		t.Fatalf("create = %d: %s", *code, body)
	}
	waitUntil(t, "launched", func() bool { return len(rig.launcher.all()) == 2 })
	if rec := rig.do(t, http.MethodPost, convPath(ConversationStopPath, rig.project, c.ID), ""); rec.Code != http.StatusOK {
		t.Fatalf("stop = %d: %s", rec.Code, rec.Body)
	}
	waitUntil(t, "session ended", func() bool { return rig.api.runner.activeSession(c.ID) == nil })
	if notices := ofKind(rig.eventsAs(t, "", c.ID), noticeEventKind); len(notices) != 0 {
		t.Errorf("notices after a person's stop = %v, want none", notices)
	}
}

// TestSessionImageRevokedFromCatalog: once the global Admin deletes a
// session's catalog image, its resume is refused (409) with an
// image_revoked notice and nothing launched, rather than falling back to
// another image; a catalog that cannot be read refuses the resume (503)
// with an image_unchecked notice; a stock session is not checked.
func TestSessionImageRevokedFromCatalog(t *testing.T) {
	t.Parallel()
	rig := newConvImages(t)
	python := rig.img.seedImage(t, "python")
	rig.allow(t, python)
	code, c, body := rig.createWith(t, map[string]any{"image_id": python})
	if *code != http.StatusCreated {
		t.Fatalf("create = %d: %s", *code, body)
	}
	rig.waitTurns(t, c.ID, 1)
	code, stock, body := rig.createWith(t, nil)
	if *code != http.StatusCreated {
		t.Fatalf("create stock = %d: %s", *code, body)
	}
	rig.waitTurns(t, stock.ID, 1)
	rig.endIdle(t, c.ID, 0)
	rig.endIdle(t, stock.ID, 1)

	// The catalog cannot be read: fail closed, with a notice.
	inCatalog := rig.api.imageInCatalog
	rig.api.imageInCatalog = func(context.Context, string) (bool, error) { return false, errors.New("connection refused") }
	if rec := rig.send(t, c.ID, "again"); rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("resume with the catalog unreadable = %d: %s; want 503", rec.Code, rec.Body)
	}
	if n := len(rig.launcher.all()); n != 2 {
		t.Errorf("%d launches after the 503, want 2", n)
	}
	if notices := ofKind(rig.eventsAs(t, "", c.ID), noticeEventKind); len(notices) != 1 || !strings.Contains(notices[0], `"code":"image_unchecked"`) {
		t.Errorf("notices after the 503 = %v, want one image_unchecked", notices)
	}
	// A stock session is not checked: it resumes.
	if rec := rig.send(t, stock.ID, "again"); rec.Code != http.StatusAccepted {
		t.Fatalf("stock resume with the catalog unreadable = %d: %s; want 202", rec.Code, rec.Body)
	}
	rig.waitTurns(t, stock.ID, 2)
	// An automatic resume's 503 leaves no notice: it is retried.
	before := len(ofKind(rig.eventsAs(t, "", c.ID), noticeEventKind))
	row, err := rig.db.GetSession(context.Background(), mustUUID(t, c.ID))
	if err != nil {
		t.Fatal(err)
	}
	if err := rig.api.checkResumeImage(context.Background(), row, false); err == nil {
		t.Error("an automatic resume with the catalog unreadable was not refused")
	}
	if after := len(ofKind(rig.eventsAs(t, "", c.ID), noticeEventKind)); after != before {
		t.Errorf("an automatic resume's 503 stored %d notices", after-before)
	}
	rig.api.imageInCatalog = inCatalog

	// Removed from the project, then deleted from the catalog.
	if _, err := rig.img.api.Remove(rig.sctx, &ProjectImageInput{ProjectID: rig.project, ImageID: python}); err != nil {
		t.Fatal(err)
	}
	if _, err := rig.img.api.Delete(rig.sctx, &HarnessImageIDInput{ImageID: python}); err != nil {
		t.Fatal(err)
	}
	rec := rig.send(t, c.ID, "again")
	if rec.Code != http.StatusConflict || !strings.Contains(rec.Body.String(), "removed from the catalog") {
		t.Fatalf("resume on a deleted image = %d: %s; want 409", rec.Code, rec.Body)
	}
	if n := len(rig.launcher.all()); n != 3 {
		t.Errorf("%d launches after the revocation, want 3", n)
	}
	notices := ofKind(rig.eventsAs(t, "", c.ID), noticeEventKind)
	if len(notices) == 0 || !strings.Contains(notices[len(notices)-1], `"code":"image_revoked"`) || !strings.Contains(notices[len(notices)-1], "start a new conversation") {
		t.Errorf("notices after the revocation = %v, want image_revoked last", notices)
	}
}

// TestLaunchFailedHintOnlyForImageFaults: the notice gives the image
// contract hint for a reason that points at the image (a pull, a container
// the runtime could not create, the driver refusing the image), and names
// any other reason, a Kubernetes API error, without it. A quota refusal is no
// failure at all (IMM-2438): TestQuotaRefusedLaunchWaitsAndRetries.
func TestLaunchFailedHintOnlyForImageFaults(t *testing.T) {
	t.Parallel()
	for why, want := range map[string]bool{
		"kube: harness pod did not start in time: not running after 2m0s: image pull: ErrImagePull: manifest unknown": true,
		"image pull: ImagePullBackOff: back-off":                                    true,
		"image pull: InvalidImageName: bad":                                         true,
		"container waiting: CreateContainerError: no such file":                     true,
		`kube: image "x" is not in reg/huddle-go-harness-claude`:                    true,
		"kube: create pod: Post https://kubernetes.default.svc: connection refused": false,
		"the harness ended before it said Hello":                                    false,
	} {
		rig := newConvImages(t)
		rig.launcher.mu.Lock()
		rig.launcher.err = errors.New(why)
		rig.launcher.mu.Unlock()
		code, c, body := rig.createWith(t, nil)
		if *code != http.StatusCreated {
			t.Fatalf("create = %d: %s", *code, body)
		}
		waitUntil(t, "session ended", func() bool { return rig.api.runner.activeSession(c.ID) == nil })
		notices := ofKind(rig.eventsAs(t, "", c.ID), noticeEventKind)
		if len(notices) != 1 {
			t.Fatalf("%q: notices = %v", why, notices)
		}
		if got := strings.Contains(notices[0], "harness contract"); got != want {
			t.Errorf("%q: hint = %v, want %v: %s", why, got, want, notices[0])
		}
	}
}

// TestLaunchFailedUnschedulableSaysOutOfRoom (IMM-2723): a pod no node would
// take is reported as "the cluster is out of room; try again in a few
// minutes", not as the scheduler's node counts, and without the image
// contract hint; the same words reach the notice whether the driver refused
// the launch or the pod timed out pending.
func TestLaunchFailedUnschedulableSaysOutOfRoom(t *testing.T) {
	t.Parallel()
	for _, why := range []string{
		"kube: harness pod did not start in time: not running after 2m0s: unschedulable: Unschedulable: 0/3 nodes are available: 1 Insufficient cpu, 2 Insufficient memory.",
		"unschedulable: Unschedulable: 0/3 nodes are available",
	} {
		rig := newConvImages(t)
		rig.launcher.mu.Lock()
		rig.launcher.err = errors.New(why)
		rig.launcher.mu.Unlock()
		code, c, body := rig.createWith(t, nil)
		if *code != http.StatusCreated {
			t.Fatalf("create = %d: %s", *code, body)
		}
		waitUntil(t, "session ended", func() bool { return rig.api.runner.activeSession(c.ID) == nil })
		notices := ofKind(rig.eventsAs(t, "", c.ID), noticeEventKind)
		if len(notices) != 1 {
			t.Fatalf("%q: notices = %v", why, notices)
		}
		if !strings.Contains(notices[0], "the cluster is out of room; try again in a few minutes") {
			t.Errorf("%q: notice = %s, want the out-of-room text", why, notices[0])
		}
		if strings.Contains(notices[0], "Insufficient") || strings.Contains(notices[0], "harness contract") {
			t.Errorf("%q: notice leaks the scheduler detail or the image hint: %s", why, notices[0])
		}
	}
}

// TestLaunchFailedVolumeAffinityIsNotOutOfRoom (IMM-2978): a pod whose
// volumes are pinned to different nodes is not "out of room": the notice says
// the storage is on different nodes and that retrying will not help, while a
// capacity reason keeps the out-of-room text.
func TestLaunchFailedVolumeAffinityIsNotOutOfRoom(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		why      string
		affinity bool
	}{
		{"unschedulable: Unschedulable: 0/4 nodes are available: 4 node(s) didn't match PersistentVolume's node affinity.", true},
		{"kube: harness pod did not start in time: not running after 2m0s: unschedulable: Unschedulable: 0/4 nodes are available: 4 node(s) had volume node affinity conflict.", true},
		{"unschedulable: Unschedulable: 0/4 nodes are available: 4 Insufficient cpu.", false},
		{"unschedulable: Unschedulable: 0/4 nodes are available: 1 Insufficient cpu, 3 node(s) didn't match PersistentVolume's node affinity.", false},
		{"unschedulable: Unschedulable: 0/4 nodes are available: 3 node(s) didn't match PersistentVolume's node affinity, 1 Too many pods.", false},
		{"unschedulable: Unschedulable: 0/4 nodes are available: 3 node(s) didn't match PersistentVolume's node affinity, 1 node(s) had untolerated taint {x: y}.", false},
	} {
		rig := newConvImages(t)
		rig.launcher.mu.Lock()
		rig.launcher.err = errors.New(tc.why)
		rig.launcher.mu.Unlock()
		code, c, body := rig.createWith(t, nil)
		if *code != http.StatusCreated {
			t.Fatalf("create = %d: %s", *code, body)
		}
		waitUntil(t, "session ended", func() bool { return rig.api.runner.activeSession(c.ID) == nil })
		notices := ofKind(rig.eventsAs(t, "", c.ID), noticeEventKind)
		if len(notices) != 1 {
			t.Fatalf("%q: notices = %v", tc.why, notices)
		}
		n := notices[0]
		if got := strings.Contains(n, "the cluster is out of room"); got == tc.affinity {
			t.Errorf("%q: out-of-room = %v, want %v: %s", tc.why, got, !tc.affinity, n)
		}
		if got := strings.Contains(n, "storage is on different nodes") && strings.Contains(n, "Waiting will not fix it"); got != tc.affinity {
			t.Errorf("%q: affinity text = %v, want %v: %s", tc.why, got, tc.affinity, n)
		}
		if strings.Contains(n, "node affinity") || strings.Contains(n, "Insufficient") || strings.Contains(n, "re-add the subscription") {
			t.Errorf("%q: notice leaks scheduler detail or a subscription hint on a session with none: %s", tc.why, n)
		}
	}
}

// TestVolumeAffinityNeedsAnUnschedulableLaunch (IMM-2978): a reason that is
// not an unschedulable pending reason is never classified as an affinity
// conflict, even if it carries the scheduler's words.
func TestVolumeAffinityNeedsAnUnschedulableLaunch(t *testing.T) {
	t.Parallel()
	if volumeAffinityConflict("image pull: ErrImagePull: didn't match PersistentVolume's node affinity") {
		t.Error("a non-unschedulable reason was classified as an affinity conflict")
	}
	if !volumeAffinityConflict("unschedulable: Unschedulable: 0/4 nodes are available: 4 node(s) didn't match PersistentVolume's node affinity.") {
		t.Error("an all-affinity unschedulable reason was not classified")
	}
}

// TestVolumeAffinityNoticeSubscriptionHint (IMM-2978): the subscription remedy
// is added only for a session that runs on one.
func TestVolumeAffinityNoticeSubscriptionHint(t *testing.T) {
	t.Parallel()
	why := "unschedulable: Unschedulable: 0/4 nodes are available: 4 node(s) didn't match PersistentVolume's node affinity."
	for _, sub := range []string{"", "sub-1"} {
		r := &sessionRun{log: zap.NewNop(), spec: runtime.Spec{Image: "img"}, subscription: sub, c: &sessionRunner{now: time.Now}}
		r.launchFailed(why)
		r.mu.Lock()
		text := string(r.pending[0].event)
		r.mu.Unlock()
		if got := strings.Contains(text, "re-add the subscription"); got != (sub != "") {
			t.Errorf("subscription %q: hint = %v: %s", sub, got, text)
		}
	}
}

// TestSessionImageNoneOnACatalogServer: a session with no image
// (stored before migration 000013) on a server with a catalog is not
// checked against it and resumes on stock; and with no stock reference
// set, a stock session reports the reference it stored.
func TestSessionImageNoneOnACatalogServer(t *testing.T) {
	t.Parallel()
	rig := newConvAPIRig(t, nil)
	c := rig.create(t, "hi")
	rig.waitTurns(t, c.ID, 1)
	rig.endIdle(t, c.ID, 0)
	rig.api.WithImages(func(context.Context, pgtype.UUID, string) (LaunchedImage, error) {
		return LaunchedImage{ID: StockImageID, Reference: "stored:1"}, nil
	}, func(context.Context, string) (bool, error) { return false, nil }, "")
	if rec := rig.send(t, c.ID, "again"); rec.Code != http.StatusAccepted {
		t.Fatalf("resume of a session with no image = %d: %s; want 202", rec.Code, rec.Body)
	}
	rig.waitTurns(t, c.ID, 2)
	if got := rig.launcher.all()[1].spec.Image; got != stockPlanImage {
		t.Errorf("resume image = %q, want stock %q", got, stockPlanImage)
	}
	s := rig.create(t, "hi")
	if s.ImageID == nil || *s.ImageID != StockImageID || s.ImageReference != "stored:1" {
		t.Errorf("stock with no stock reference set = %v %q, want the stored one", s.ImageID, s.ImageReference)
	}
}
