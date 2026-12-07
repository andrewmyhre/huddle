package server

import (
	"context"
	"net/http"
	"strings"
	"sync"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/andrewmyhre/huddle/db/sqlc"
)

// memInjectStore is HarnessInjector's store: the image rig's catalog and an
// in-memory session_harness_cli.
type memInjectStore struct {
	images *memImageStore
	mu     sync.Mutex
	rec    map[pgtype.UUID]string
}

func (m *memInjectStore) GetHarnessImage(ctx context.Context, id pgtype.UUID) (sqlc.HarnessImage, error) {
	return m.images.GetHarnessImage(ctx, id)
}

func (m *memInjectStore) GetSessionHarnessCli(_ context.Context, id pgtype.UUID) (sqlc.SessionHarnessCli, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if img, ok := m.rec[id]; ok {
		return sqlc.SessionHarnessCli{SessionID: id, Image: img}, nil
	}
	return sqlc.SessionHarnessCli{}, pgx.ErrNoRows
}

func (m *memInjectStore) RecordSessionHarnessCli(_ context.Context, arg sqlc.RecordSessionHarnessCliParams) (sqlc.SessionHarnessCli, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if _, ok := m.rec[arg.SessionID]; !ok {
		m.rec[arg.SessionID] = arg.Image
	}
	return sqlc.SessionHarnessCli{SessionID: arg.SessionID, Image: m.rec[arg.SessionID]}, nil
}

// TestToolboxInjection (IMM-3087): a session on a toolbox image is launched
// with the harness CLI image, the first launch records it, and a resume runs
// the recorded one even when the server's has changed since; a session on an
// image that is no toolbox is never injected; and the session read shows it.
func TestToolboxInjection(t *testing.T) {
	t.Parallel()
	rig := newConvImages(t)
	store := &memInjectStore{images: rig.img.store, rec: map[pgtype.UUID]string{}}
	cliA := testImagePrefix + "cli@sha256:" + strings.Repeat("a", 64)
	cliB := testImagePrefix + "cli@sha256:" + strings.Repeat("b", 64)
	inj := &HarnessInjector{store: store, cli: cliA}
	rig.api.WithHarnessInjection(inj)

	toolbox, plain := rig.img.seedImage(t, "toolbox"), rig.img.seedImage(t, "plain")
	rig.allow(t, toolbox)
	rig.allow(t, plain)
	patch := &PatchHarnessImageInput{ImageID: toolbox}
	on := true
	patch.Body.Toolbox = &on
	if out, err := rig.img.api.Patch(rig.sctx, patch); err != nil || !out.Body.Image.Toolbox {
		t.Fatalf("patch toolbox = %+v, %v", out, err)
	}

	code, c, body := rig.createWith(t, map[string]any{"image_id": toolbox})
	if *code != http.StatusCreated {
		t.Fatalf("create = %d: %s", *code, body)
	}
	rig.waitTurns(t, c.ID, 1)
	if got := rig.launcher.all()[0].spec.HarnessCLIImage; got != cliA {
		t.Fatalf("first launch harness CLI image = %q, want %q", got, cliA)
	}

	// The deploy moves on to another harness; the session keeps its own.
	inj.cli = cliB
	rig.endIdle(t, c.ID, 0)
	if rec := rig.send(t, c.ID, "again"); rec.Code != http.StatusAccepted {
		t.Fatalf("resume = %d: %s", rec.Code, rec.Body)
	}
	rig.waitTurns(t, c.ID, 2)
	if got := rig.launcher.all()[1].spec.HarnessCLIImage; got != cliA {
		t.Errorf("resume harness CLI image = %q, want the first launch's %q", got, cliA)
	}
	if got := rig.get(t, c.ID).Body.Conversation.HarnessCLIImage; got != cliA {
		t.Errorf("session read harness_cli_image = %q, want %q", got, cliA)
	}

	// Un-marking the image does not strand the session without a harness:
	// its next launch still injects the recorded one.
	off := false
	unmark := &PatchHarnessImageInput{ImageID: toolbox}
	unmark.Body.Toolbox = &off
	if _, err := rig.img.api.Patch(rig.sctx, unmark); err != nil {
		t.Fatal(err)
	}
	if got, err := inj.ImageFor(context.Background(), sqlc.Session{ID: mustUUID(t, c.ID), ImageID: mustUUID(t, toolbox)}); err != nil || got != cliA {
		t.Errorf("after un-marking, ImageFor = %q, %v; want the recorded %q", got, err, cliA)
	}
	if _, err := rig.img.api.Patch(rig.sctx, patch); err != nil {
		t.Fatal(err)
	}

	// A new session starts on the new one.
	code, c2, body := rig.createWith(t, map[string]any{"image_id": toolbox})
	if *code != http.StatusCreated {
		t.Fatalf("second create = %d: %s", *code, body)
	}
	rig.waitTurns(t, c2.ID, 1)

	// An image that is no toolbox keeps the old path.
	code, c3, body := rig.createWith(t, map[string]any{"image_id": plain})
	if *code != http.StatusCreated {
		t.Fatalf("plain create = %d: %s", *code, body)
	}
	rig.waitTurns(t, c3.ID, 1)
	var sawB, sawPlain bool
	for _, l := range rig.launcher.all() {
		switch {
		case l.spec.Image == testImagePrefix+"toolbox"+testDigest && l.spec.HarnessCLIImage == cliB:
			sawB = true
		case l.spec.Image == testImagePrefix+"plain"+testDigest:
			sawPlain = true
			if l.spec.HarnessCLIImage != "" {
				t.Errorf("a non-toolbox image was injected with %q", l.spec.HarnessCLIImage)
			}
		}
	}
	if !sawB || !sawPlain {
		t.Errorf("launches seen: new session on the new harness %v, plain image %v", sawB, sawPlain)
	}
	if got := rig.get(t, c3.ID).Body.Conversation.HarnessCLIImage; got != "" {
		t.Errorf("plain session reads harness_cli_image %q", got)
	}
}

// TestToolboxWithoutHarnessImageRefuses: a toolbox image with no harness CLI
// image configured (and none recorded) is a launch error, not a pod that can
// never say Hello.
func TestToolboxWithoutHarnessImageRefuses(t *testing.T) {
	t.Parallel()
	rig := newConvImages(t)
	store := &memInjectStore{images: rig.img.store, rec: map[pgtype.UUID]string{}}
	inj := &HarnessInjector{store: store}
	toolbox := rig.img.seedImage(t, "toolbox")
	patch := &PatchHarnessImageInput{ImageID: toolbox}
	on := true
	patch.Body.Toolbox = &on
	if _, err := rig.img.api.Patch(rig.sctx, patch); err != nil {
		t.Fatal(err)
	}
	var id pgtype.UUID
	if err := id.Scan(toolbox); err != nil {
		t.Fatal(err)
	}
	if got, err := inj.ImageFor(context.Background(), sqlc.Session{ID: mustUUID(t, rig.project), ImageID: id}); err != errToolboxNoHarness || got != "" {
		t.Errorf("ImageFor = %q, %v; want errToolboxNoHarness", got, err)
	}
	// The stock image and a session with no image are never injected.
	stock := mustUUID(t, StockImageID)
	for _, row := range []sqlc.Session{{ID: id, ImageID: stock}, {ID: id}} {
		if got, err := inj.ImageFor(context.Background(), row); got != "" || err != nil {
			t.Errorf("ImageFor(%+v) = %q, %v; want none", row.ImageID, got, err)
		}
	}
}
