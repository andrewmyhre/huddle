package server

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"testing"

	"github.com/danielgtaylor/huma/v2"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/andrewmyhre/huddle/db/sqlc"
	kv "github.com/andrewmyhre/huddle/volumes"
)

const (
	storageProject = "11111111-2222-4333-8444-555555555555"
	storageSession = "7d1f5c0e-3a42-4b8e-9d6a-0c2b4e8f1a39"
)

type fakeInspector struct {
	claims            []kv.ClaimInfo
	err               error
	gotProject, gotID string
}

func (f *fakeInspector) ProjectStorage(_ context.Context, p string) ([]kv.ClaimInfo, error) {
	f.gotProject = p
	return f.claims, f.err
}

func (f *fakeInspector) SessionStorage(_ context.Context, p, s string) ([]kv.ClaimInfo, error) {
	f.gotProject, f.gotID = p, s
	return f.claims, f.err
}

type fakeStorageSessions struct{ row sqlc.Session }

func (f fakeStorageSessions) GetSession(_ context.Context, id pgtype.UUID) (sqlc.Session, error) {
	if id != f.row.ID {
		return sqlc.Session{}, pgx.ErrNoRows
	}
	return f.row, nil
}

func storageRig(t *testing.T) (*StorageAPI, *fakeInspector) {
	t.Helper()
	var p, s pgtype.UUID
	if err := p.Scan(storageProject); err != nil {
		t.Fatal(err)
	}
	if err := s.Scan(storageSession); err != nil {
		t.Fatal(err)
	}
	f := &fakeInspector{claims: []kv.ClaimInfo{{
		Name: "project-x-files", Role: kv.RoleFiles, StorageClass: "nfs", AccessModes: []string{"ReadWriteMany"},
		RequestedSize: "5Gi", Phase: "Bound", PinKnown: true,
		Mounts: []kv.ClaimMount{{Pod: "h-1", SessionID: storageSession, Phase: "Running", Node: "n1"}},
	}}}
	return NewStorageAPI(f, fakeStorageSessions{row: sqlc.Session{ID: s, ProjectID: p}}, nil), f
}

func TestStorageProjectAnswersTheClaims(t *testing.T) {
	a, f := storageRig(t)
	out, err := a.Project(context.Background(), &ProjectStorageInput{ProjectID: storageProject})
	if err != nil {
		t.Fatal(err)
	}
	if f.gotProject != storageProject {
		t.Errorf("inspected project %q", f.gotProject)
	}
	c := out.Body.Claims[0]
	if c.Role != "files" || c.Phase != "Bound" || len(c.MountedBy) != 1 || c.MountedBy[0].Pod != "h-1" || c.NodePin == nil {
		t.Errorf("claim = %+v", c)
	}
	// The migration field is absent for now, not false.
	raw, _ := json.Marshal(c)
	var m map[string]any
	_ = json.Unmarshal(raw, &m)
	if _, ok := m["differs_from_settings"]; ok {
		t.Errorf("differs_from_settings present: %s", raw)
	}
}

func TestStorageSessionOfAnotherProjectIs404(t *testing.T) {
	a, f := storageRig(t)
	if _, err := a.Session(context.Background(), &SessionStorageInput{ProjectID: storageProject, SessionID: storageSession}); err != nil {
		t.Fatal(err)
	}
	if f.gotID != storageSession {
		t.Errorf("inspected session %q", f.gotID)
	}
	for name, in := range map[string]SessionStorageInput{
		"other project":  {ProjectID: "99999999-2222-4333-8444-555555555555", SessionID: storageSession},
		"unknown":        {ProjectID: storageProject, SessionID: "99999999-2222-4333-8444-555555555555"},
		"not a uuid":     {ProjectID: storageProject, SessionID: "nope"},
		"bad project id": {ProjectID: "nope", SessionID: storageSession},
	} {
		_, err := a.Session(context.Background(), &in)
		var se huma.StatusError
		if !errors.As(err, &se) || se.GetStatus() != http.StatusNotFound {
			t.Errorf("%s: err = %v, want 404", name, err)
		}
	}
}

func TestStorageClusterFailureIs502(t *testing.T) {
	a, f := storageRig(t)
	f.err = errors.New("boom")
	_, err := a.Project(context.Background(), &ProjectStorageInput{ProjectID: storageProject})
	var se huma.StatusError
	if !errors.As(err, &se) || se.GetStatus() != http.StatusBadGateway {
		t.Errorf("err = %v, want 502", err)
	}
}
