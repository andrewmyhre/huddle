package server

import (
	"context"
	"errors"
	"testing"

	"github.com/danielgtaylor/huma/v2"

	"github.com/andrewmyhre/huddle/db"
)

// The install-provider handlers (IMM-2727) called directly over the test
// Postgres. Their routes, permissions and the guard are tested in
// cmd/huddle-go/providers_install_test.go.

func installProviderAPI(t *testing.T) (*ProviderAPI, func(string) int) {
	t.Helper()
	pool := testDBPool(t)
	api := allowLoopbackUpstreams(t, NewProviderAPI(pool, newTestBox(t), nil))
	count := func(q string) int {
		var n int
		if err := pool.QueryRow(context.Background(), q).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	return api, count
}

func createInstall(t *testing.T, api *ProviderAPI, name string) Provider {
	t.Helper()
	in := &InstallCreateProviderInput{}
	in.Body.Name, in.Body.Kind = name, KindDeepSeek
	out, err := api.InstallCreate(context.Background(), in)
	if err != nil {
		t.Fatalf("InstallCreate %s: %v", name, err)
	}
	return out.Body
}

// TestInstallProviderLifecycle: the first create makes the install
// organization row, later ones reuse it, the providers live in it and in no
// other organization, and read, patch and delete reach exactly those.
func TestInstallProviderLifecycle(t *testing.T) {
	t.Parallel()
	api, count := installProviderAPI(t)
	ctx := context.Background()

	list, err := api.InstallList(ctx, nil)
	if err != nil || list.Body.Providers == nil || len(list.Body.Providers) != 0 {
		t.Fatalf("InstallList before any = %+v, %v, want an empty non-nil list", list, err)
	}
	if n := count(`SELECT count(*) FROM organizations WHERE is_install`); n != 0 {
		t.Fatalf("%d install rows after a list, want 0", n)
	}

	a := createInstall(t, api, "a")
	createInstall(t, api, "b")
	if n := count(`SELECT count(*) FROM organizations WHERE is_install AND id = '` + db.InstallOrganizationID + `' AND slug = '` + db.InstallOrganizationSlug + `'`); n != 1 {
		t.Fatalf("%d install rows after two creates, want 1", n)
	}
	if n := count(`SELECT count(*) FROM providers WHERE organization_id = '` + db.InstallOrganizationID + `'`); n != 2 {
		t.Fatalf("%d providers in the install organization, want 2", n)
	}
	if list, _ = api.InstallList(ctx, nil); len(list.Body.Providers) != 2 {
		t.Fatalf("InstallList = %d providers, want 2", len(list.Body.Providers))
	}

	patch := &InstallPatchProviderInput{InstallProviderRef: InstallProviderRef{ProviderID: a.ID}}
	patch.Body.Name.Sent, patch.Body.Name.Value = true, "renamed"
	if out, err := api.InstallPatch(ctx, patch); err != nil || out.Body.Name != "renamed" {
		t.Fatalf("InstallPatch = %+v, %v", out, err)
	}
	if _, err := api.InstallDelete(ctx, &InstallProviderRef{ProviderID: a.ID}); err != nil {
		t.Fatalf("InstallDelete: %v", err)
	}
	if _, err := api.InstallDelete(ctx, &InstallProviderRef{ProviderID: a.ID}); !isStatus(err, 404) {
		t.Errorf("second InstallDelete = %v, want 404", err)
	}
	if _, err := api.InstallPatch(ctx, patch); !isStatus(err, 404) {
		t.Errorf("InstallPatch of a deleted provider = %v, want 404", err)
	}
}

// TestInstallProviderBeforeTheRowExists: patch, delete and models are 404
// while no install provider has made the row.
func TestInstallProviderBeforeTheRowExists(t *testing.T) {
	t.Parallel()
	api, _ := installProviderAPI(t)
	ctx := context.Background()
	const id = "11111111-1111-4111-8111-111111111111"
	patch := &InstallPatchProviderInput{InstallProviderRef: InstallProviderRef{ProviderID: id}}
	patch.Body.Name.Sent, patch.Body.Name.Value = true, "x"
	if _, err := api.InstallPatch(ctx, patch); !isStatus(err, 404) {
		t.Errorf("InstallPatch = %v, want 404", err)
	}
	if _, err := api.InstallDelete(ctx, &InstallProviderRef{ProviderID: id}); !isStatus(err, 404) {
		t.Errorf("InstallDelete = %v, want 404", err)
	}
	if _, err := api.InstallModels(ctx, &InstallProviderModelsRef{InstallProviderRef: InstallProviderRef{ProviderID: id}}); !isStatus(err, 404) {
		t.Errorf("InstallModels = %v, want 404", err)
	}
}

// TestInstallProviderSlugTaken: an organization that already holds the slug
// "install" (made before OrganizationAPI.Create refused it) makes the
// first create fail, and nothing is half-made.
func TestInstallProviderSlugTaken(t *testing.T) {
	t.Parallel()
	api, count := installProviderAPI(t)
	if _, err := api.pool.Exec(context.Background(),
		`INSERT INTO organizations (id, slug, name, created_by) VALUES ('c1000000-0000-4000-8000-0000000000c1', $1, 'Squatter', 'u1')`, db.InstallOrganizationSlug); err != nil {
		t.Fatal(err)
	}
	in := &InstallCreateProviderInput{}
	in.Body.Name, in.Body.Kind = "a", KindDeepSeek
	_, err := api.InstallCreate(context.Background(), in)
	var se huma.StatusError
	if !errors.As(err, &se) || se.GetStatus() != 409 || se.Error() != "an organization already holds the reserved slug install; rename or delete it before adding install providers" {
		t.Fatalf("InstallCreate with the slug taken = %v, want 409 with the slug message", err)
	}
	if n := count(`SELECT count(*) FROM organizations WHERE is_install`); n != 0 {
		t.Errorf("%d install rows, want 0", n)
	}
	if n := count(`SELECT count(*) FROM providers`); n != 0 {
		t.Errorf("%d providers, want 0", n)
	}
}

func isStatus(err error, code int) bool {
	var se huma.StatusError
	return errors.As(err, &se) && se.GetStatus() == code
}
