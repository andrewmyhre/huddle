package server

import (
	"context"
	"net/http"
	"slices"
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

// TestCatalogImageInjection (IMM-3087, IMM-3112): a session on any catalog
// image but the stock one is launched with the harness CLI image, with no
// per-image flag; the first launch records it, and a resume runs the recorded
// one even when the server's has changed since; and the session read shows
// it.
func TestCatalogImageInjection(t *testing.T) {
	t.Parallel()
	rig := newConvImages(t)
	store := &memInjectStore{images: rig.img.store, rec: map[pgtype.UUID]string{}}
	cliA := testImagePrefix + "cli@sha256:" + strings.Repeat("a", 64)
	cliB := testImagePrefix + "cli@sha256:" + strings.Repeat("b", 64)
	inj := &HarnessInjector{store: store, cli: cliA}
	rig.api.WithHarnessInjection(inj)

	plain := rig.img.seedImage(t, "plain")
	rig.allow(t, plain)

	code, c, body := rig.createWith(t, map[string]any{"image_id": plain})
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

	// A new session starts on the new one.
	code, c2, body := rig.createWith(t, map[string]any{"image_id": plain})
	if *code != http.StatusCreated {
		t.Fatalf("second create = %d: %s", *code, body)
	}
	rig.waitTurns(t, c2.ID, 1)
	var sawB bool
	for _, l := range rig.launcher.all() {
		if l.spec.Image == testImagePrefix+"plain"+testDigest && l.spec.HarnessCLIImage == cliB {
			sawB = true
		}
	}
	if !sawB {
		t.Error("a new session was not launched on the new harness CLI image")
	}
	if got := rig.get(t, c2.ID).Body.Conversation.HarnessCLIImage; got != cliB {
		t.Errorf("second session reads harness_cli_image %q, want %q", got, cliB)
	}
}

// TestInjectionImageFor (IMM-3112): ImageFor over every case. A plain catalog
// image is injected with no flag; the stock image and a session with no image
// never are; a recorded image is reused first, even with none configured and
// after the catalog image is deleted; a deleted image with no record runs as
// it is; and a catalog image with neither a configured nor a recorded harness
// CLI image is a launch error, not a pod that can never say Hello.
func TestInjectionImageFor(t *testing.T) {
	t.Parallel()
	rig := newConvImages(t)
	store := &memInjectStore{images: rig.img.store, rec: map[pgtype.UUID]string{}}
	cli := testImagePrefix + "cli@sha256:" + strings.Repeat("c", 64)
	old := testImagePrefix + "cli@sha256:" + strings.Repeat("d", 64)
	ctx := context.Background()
	img := mustUUID(t, rig.img.seedImage(t, "plain"))
	stock := mustUUID(t, StockImageID)
	newSession := func() pgtype.UUID {
		id, err := newUUID()
		if err != nil {
			t.Fatal(err)
		}
		return id
	}

	configured := &HarnessInjector{store: store, cli: cli}
	none := &HarnessInjector{store: store}

	if got, err := configured.ImageFor(ctx, sqlc.Session{ID: newSession(), ImageID: img}); err != nil || got != cli {
		t.Errorf("plain catalog image: ImageFor = %q, %v; want %q", got, err, cli)
	}
	if got, err := none.ImageFor(ctx, sqlc.Session{ID: newSession(), ImageID: img}); err != errNoHarnessCLI || got != "" {
		t.Errorf("no harness CLI image configured: ImageFor = %q, %v; want errNoHarnessCLI", got, err)
	}
	for _, row := range []sqlc.Session{{ID: newSession(), ImageID: stock}, {ID: newSession()}} {
		if got, err := configured.ImageFor(ctx, row); got != "" || err != nil {
			t.Errorf("ImageFor(%+v) = %q, %v; want none", row.ImageID, got, err)
		}
	}

	// A resume keeps its recorded image, whatever is configured now.
	resumed := newSession()
	store.rec[resumed] = old
	for _, inj := range []*HarnessInjector{configured, none} {
		if got, err := inj.ImageFor(ctx, sqlc.Session{ID: resumed, ImageID: img}); err != nil || got != old {
			t.Errorf("resume: ImageFor = %q, %v; want the recorded %q", got, err, old)
		}
	}

	// The image is deleted: the recorded session keeps its harness, and one
	// with no record runs the stored reference as it is.
	rig.img.store.mu.Lock()
	rig.img.store.state.images = slices.DeleteFunc(rig.img.store.state.images, func(h sqlc.HarnessImage) bool { return h.ID == img })
	rig.img.store.mu.Unlock()
	if got, err := configured.ImageFor(ctx, sqlc.Session{ID: resumed, ImageID: img}); err != nil || got != old {
		t.Errorf("deleted image, recorded: ImageFor = %q, %v; want %q", got, err, old)
	}
	if got, err := configured.ImageFor(ctx, sqlc.Session{ID: newSession(), ImageID: img}); err != nil || got != "" {
		t.Errorf("deleted image, no record: ImageFor = %q, %v; want none", got, err)
	}
}
