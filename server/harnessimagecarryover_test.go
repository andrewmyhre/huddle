package server

import (
	"context"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5/pgtype"

	"github.com/andrewmyhre/huddle/db/sqlc"
)

// TestCarryOverTypeImages (IMM-3109, release 1): a typed entry takes the
// digest the deploy built for its type as its stored reference, is audited,
// and loses its type; a second start changes nothing; a typed entry whose
// type the deploy does not name is left alone; launches read the stored
// reference. In memory, no Postgres.
func TestCarryOverTypeImages(t *testing.T) {
	t.Parallel()
	rig := newImageRig(t, testImagePrefix)
	ctx := context.Background()
	oldRef, newRef := testImagePrefix+"ops"+testDigest, testImagePrefix+"ops"+testDigest2
	opsID := rig.create(t, tag("ops"), oldRef)
	otherID := rig.create(t, tag("media"), testImagePrefix+"media"+testDigest)
	untypedID := rig.create(t, tag("plain"), testImagePrefix+"plain"+testDigest)
	typed := func(id, typ string) {
		for i, h := range rig.store.state.images {
			if uuidString(h.ID) == id {
				rig.store.state.images[i].ImageType = pgtype.Text{String: typ, Valid: true}
			}
		}
	}
	typed(opsID, "ops")
	typed(otherID, "media")
	get := func(id string) sqlc.HarnessImage {
		t.Helper()
		h, err := rig.store.GetHarnessImage(ctx, mustUUID(t, id))
		if err != nil {
			t.Fatal(err)
		}
		return h
	}
	types := map[string]string{"ops": newRef, "claude": testImagePrefix + "claude" + testDigest2, "bad": "not a reference"}
	auditBefore := len(rig.store.state.audit)

	if n := rig.api.CarryOverTypeImages(ctx, types); n != 1 {
		t.Fatalf("carried %d, want 1", n)
	}
	if h := get(opsID); h.Reference != newRef || h.ImageType.Valid {
		t.Errorf("ops after = reference %q type %+v, want %q and NULL", h.Reference, h.ImageType, newRef)
	}
	if h := get(otherID); h.Reference != testImagePrefix+"media"+testDigest || h.ImageType.String != "media" {
		t.Errorf("an entry whose type is not in the map changed: %+v", h)
	}
	if h := get(untypedID); h.Reference != testImagePrefix+"plain"+testDigest {
		t.Errorf("an untyped entry changed: %+v", h)
	}
	if len(rig.store.state.audit) != auditBefore+1 {
		t.Fatalf("audit rows %d, want one more than %d", len(rig.store.state.audit), auditBefore)
	}
	ev := rig.store.state.audit[len(rig.store.state.audit)-1]
	want := "reference " + oldRef + " -> " + newRef + " (carried over from the deploy-built type image, IMM-3109)"
	if ev.Detail != want || ev.Kind != "image" || ev.Actor != "system" || !strings.Contains(ev.Subject, tag("ops")) {
		t.Errorf("audit = %+v, want detail %q", ev, want)
	}

	// A second start changes nothing.
	snapshot := rig.store.state.clone()
	if n := rig.api.CarryOverTypeImages(ctx, types); n != 0 {
		t.Errorf("second start carried %d, want 0", n)
	}
	if len(rig.store.state.audit) != len(snapshot.audit) || get(opsID).Reference != newRef {
		t.Errorf("second start changed state")
	}

	// Launches read the stored reference only: the entry's own, whatever
	// the type map says now.
	project := mustUUID(t, rig.project)
	if rec := rig.do(t, "POST", projectImagesPath(rig.project), jsonBody(map[string]any{"image_id": opsID})); rec.Code != 201 {
		t.Fatal(rec.Body)
	}
	got, err := rig.api.LaunchImage(ctx, project, opsID)
	if err != nil || got.Reference != newRef {
		t.Errorf("launch = %+v, %v; want the stored reference %s", got, err, newRef)
	}
	typed(otherID, "media")
	if rec := rig.do(t, "POST", projectImagesPath(rig.project), jsonBody(map[string]any{"image_id": otherID})); rec.Code != 201 {
		t.Fatal(rec.Body)
	}
	got, err = rig.api.LaunchImage(ctx, project, otherID)
	if err != nil || got.Reference != testImagePrefix+"media"+testDigest {
		t.Errorf("a still-typed entry launches %+v, %v; want its stored reference", got, err)
	}
}

// TestCarryOverTypeImagesOverPostgres needs Postgres (HUDDLE_TEST_DATABASE_URL,
// CI): the carry-over query sets the reference, clears the type and writes
// the audit row, and a second run touches nothing.
func TestCarryOverTypeImagesOverPostgres(t *testing.T) {
	t.Parallel()
	pool := testDBPool(t)
	ctx := context.Background()
	q := sqlc.New(pool)
	a := NewHarnessImageAPI(pool, testStockImage, testImagePrefix, "", nil).WithRegistryChecker(foundRegistry{})
	sctx := noteRequestSession(ctx, &Session{UserID: testSub})
	in := &CreateHarnessImageInput{}
	in.Body.Name, in.Body.Tag, in.Body.Reference = "huddle-go-harness-carryover", "main", testImagePrefix+"carryover"+testDigest
	created, err := a.Create(sctx, in)
	if err != nil {
		t.Fatal(err)
	}
	id := mustUUID(t, created.Body.Image.ID)
	if _, err := pool.Exec(ctx, `UPDATE harness_images SET image_type = 'carryover' WHERE id = $1`, id); err != nil {
		t.Fatal(err)
	}
	newRef := testImagePrefix + "carryover" + testDigest2
	types := map[string]string{"carryover": newRef}
	if n := a.CarryOverTypeImages(ctx, types); n < 1 {
		t.Fatalf("carried %d, want at least the one", n)
	}
	row, err := q.GetHarnessImage(ctx, id)
	if err != nil || row.Reference != newRef || row.ImageType.Valid {
		t.Fatalf("row = %+v, %v; want the env digest and no type", row, err)
	}
	var audits int
	if err := pool.QueryRow(ctx, `SELECT count(*) FROM instance_audit_events WHERE kind = 'image' AND subject LIKE $1 AND detail LIKE '%carried over from the deploy-built type image, IMM-3109)'`, "%"+uuidString(id)+"%").Scan(&audits); err != nil || audits != 1 {
		t.Errorf("audit rows = %d, %v; want 1", audits, err)
	}
	a.CarryOverTypeImages(ctx, types)
	if err := pool.QueryRow(ctx, `SELECT count(*) FROM instance_audit_events WHERE kind = 'image' AND subject LIKE $1 AND detail LIKE '%IMM-3109)'`, "%"+uuidString(id)+"%").Scan(&audits); err != nil || audits != 1 {
		t.Errorf("after a second run audit rows = %d, %v; want still 1", audits, err)
	}
}
