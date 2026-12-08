package server

import (
	"context"
	"errors"
	"net/http"
	"testing"

	"github.com/danielgtaylor/huma/v2"

	"github.com/andrewmyhre/huddle/db"
	"github.com/andrewmyhre/huddle/db/sqlc"
)

// The image catalog and project images over the real test Postgres
// (IMM-2482): the queries, the conflict and foreign-key answers, the
// one-default flip and both audit tables. Runs only where
// HUDDLE_TEST_DATABASE_URL is set (CI).
func TestHarnessImagesOverPostgres(t *testing.T) {
	t.Parallel()
	pool := testDBPool(t)
	ctx := context.Background()
	q := sqlc.New(pool)
	project, err := newUUID()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := q.CreateProject(ctx, sqlc.CreateProjectParams{ID: project, Slug: "media-images", Name: "media", CreatedBy: testSub, OrganizationID: db.DefaultOrganization()}); err != nil {
		t.Fatal(err)
	}
	a := NewHarnessImageAPI(pool, testStockImage, testImagePrefix, "", nil).WithRegistryChecker(foundRegistry{})
	sctx := noteRequestSession(ctx, &Session{UserID: testSub})
	pid := uuidString(project)
	status := func(err error) int {
		var se huma.StatusError
		if errors.As(err, &se) {
			return se.GetStatus()
		}
		if err != nil {
			return -1
		}
		return 0
	}

	list, err := a.ListProject(ctx, &ProjectImagesInput{ProjectID: pid})
	if err != nil || len(list.Body.Images) != 1 || list.Body.DefaultImageID != StockImageID || list.Body.Images[0].Reference != testStockImage {
		t.Fatalf("a new project's images = %+v, %v; want the stock image as default at %s", list, err, testStockImage)
	}

	in := &CreateHarnessImageInput{}
	in.Body.Registry, in.Body.Name, in.Body.Tag, in.Body.Reference = testRegistry, "huddle-go-harness-python", "main", testImagePrefix+"python"+testDigest
	created, err := a.Create(sctx, in)
	if err != nil {
		t.Fatal(err)
	}
	// IMM-3113: the parts come back, and the name column holds them
	// composed, as pods of the previous release read it.
	if c := created.Body.Image; c.Registry != testRegistry || c.Name != "huddle-go-harness-python" || c.Tag != "main" {
		t.Errorf("created %+v, want the registry, name and tag sent", c)
	}
	var full string
	if err := pool.QueryRow(ctx, `SELECT name FROM harness_images WHERE id = $1`, mustUUID(t, created.Body.Image.ID)).Scan(&full); err != nil || full != tag("python") {
		t.Errorf("the name column = %q, %v; want %s", full, err, tag("python"))
	}
	img := created.Body.Image.ID
	if _, err := a.Create(sctx, in); status(err) != http.StatusConflict {
		t.Errorf("a duplicate name: %v, want 409", err)
	}
	patch := &PatchHarnessImageInput{ImageID: img}
	patch.Body.Name.Sent, patch.Body.Name.Value = true, "stock"
	if _, err := a.Patch(sctx, patch); status(err) != http.StatusUnprocessableEntity {
		t.Errorf("renaming to stock, which is not under the prefix: %v, want 422", err)
	}
	// A new tag of the same repository: the parts and the name column move
	// together.
	retag := &PatchHarnessImageInput{ImageID: img}
	retag.Body.Tag.Sent, retag.Body.Tag.Value = true, "v2"
	if out, err := a.Patch(sctx, retag); err != nil || out.Body.Image.Tag != "v2" || out.Body.Image.Name != "huddle-go-harness-python" {
		t.Errorf("retag = %+v, %v; want tag v2", out, err)
	}
	if err := pool.QueryRow(ctx, `SELECT name FROM harness_images WHERE id = $1`, mustUUID(t, img)).Scan(&full); err != nil || full != testImagePrefix+"python:v2" {
		t.Errorf("the name column after the retag = %q, %v", full, err)
	}

	allow := &AllowProjectImageInput{ProjectID: pid}
	allow.Body.ImageID = img
	if _, err := a.Allow(sctx, allow); err != nil {
		t.Fatal(err)
	}
	if _, err := a.Allow(sctx, allow); status(err) != http.StatusConflict {
		t.Errorf("allow again: %v, want 409", err)
	}
	if _, err := a.Delete(sctx, &HarnessImageIDInput{ImageID: img}); status(err) != http.StatusConflict {
		t.Errorf("deleting an allowed image: %v, want 409", err)
	}
	if _, err := a.Delete(sctx, &HarnessImageIDInput{ImageID: StockImageID}); status(err) != http.StatusConflict {
		t.Errorf("deleting the stock image: %v, want 409", err)
	}
	if _, err := a.Remove(sctx, &ProjectImageInput{ProjectID: pid, ImageID: StockImageID}); status(err) != http.StatusConflict {
		t.Errorf("removing the default: %v, want 409", err)
	}
	def := &SetProjectDefaultImageInput{ProjectID: pid}
	def.Body.ImageID = img
	if _, err := a.SetDefault(sctx, def); err != nil {
		t.Fatal(err)
	}
	got, err := a.LaunchImage(ctx, project, "")
	if err != nil || got.ID != img || got.Reference != testImagePrefix+"python"+testDigest {
		t.Errorf("the default after the flip = %+v, %v", got, err)
	}
	if _, err := a.Remove(sctx, &ProjectImageInput{ProjectID: pid, ImageID: StockImageID}); err != nil {
		t.Errorf("removing the stock image once not the default: %v", err)
	}
	if _, err := a.Remove(sctx, &ProjectImageInput{ProjectID: pid, ImageID: StockImageID}); status(err) != http.StatusNotFound {
		t.Errorf("removing it again: %v, want 404", err)
	}

	events, err := q.ListProjectAuditEvents(ctx, sqlc.ListProjectAuditEventsParams{ProjectID: project, Kind: "image", RowLimit: 10})
	if err != nil {
		t.Fatal(err)
	}
	var actions []string
	for _, e := range events {
		actions = append(actions, e.Action)
	}
	if len(actions) != 3 || actions[0] != "disable" || actions[1] != "default" || actions[2] != "enable" {
		t.Errorf("project audit = %v, want disable, default, enable", actions)
	}
	cat, err := a.AuditEvents(ctx, nil)
	// Newest first: the retag (IMM-3113), then the create.
	if err != nil || len(cat.Body.Events) != 2 || cat.Body.Events[0].Action != "patch" || cat.Body.Events[0].Detail != "tag main -> v2" ||
		cat.Body.Events[1].Action != "create" || cat.Body.Events[1].Actor != testSub {
		t.Errorf("catalog audit = %+v, %v; want the retag, then the create", cat, err)
	}

	// IMM-2619: resources round-trip through the new columns, and an empty
	// string returns one to NULL (the default).
	rp := &PatchHarnessImageInput{ImageID: img}
	rp.Body.MemoryLimit.Sent, rp.Body.MemoryLimit.Value = true, "4Gi"
	rp.Body.CPULimit.Sent, rp.Body.CPULimit.Value = true, "3"
	if out, err := a.Patch(sctx, rp); err != nil || out.Body.Image.MemoryLimit != "4Gi" || out.Body.Image.CPULimit != "3" {
		t.Fatalf("patch resources = %+v, %v", out, err)
	}
	if got, err := a.ImageResources(ctx, img); err != nil || got.MemoryLimit != "4Gi" || got.CPULimit != "3" || got.MemoryRequest != "" {
		t.Errorf("ImageResources over Postgres = %+v, %v", got, err)
	}
	rp = &PatchHarnessImageInput{ImageID: img}
	rp.Body.MemoryLimit.Sent, rp.Body.CPULimit.Sent = true, true
	if out, err := a.Patch(sctx, rp); err != nil || out.Body.Image.MemoryLimit != "" || out.Body.Image.CPULimit != "" {
		t.Fatalf("clear resources = %+v, %v", out, err)
	}
	// The project goes; its rows go with it, and the image can be deleted.
	if _, err := q.DeleteProject(ctx, project); err != nil {
		t.Fatal(err)
	}
	if _, err := a.Delete(sctx, &HarnessImageIDInput{ImageID: img}); err != nil {
		t.Errorf("deleting a free image: %v", err)
	}
	cat, err = a.AuditEvents(ctx, nil)
	if err != nil || cat.Body.Events[0].Action != "delete" {
		t.Errorf("catalog audit after delete = %+v, %v", cat, err)
	}
}
