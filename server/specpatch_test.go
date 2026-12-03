package server

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	coreserver "github.com/andrewmyhre/go-web-base/core/server"
)

type statusOutput struct {
	Status int
	Body   struct {
		Name string `json:"name"`
	}
}

type noStatusOutput struct {
	Body struct {
		Name string `json:"name"`
	}
}

func statusHandler(context.Context, *struct{}) (*statusOutput, error) {
	out := &statusOutput{}
	out.Body.Name = "x"
	return out, nil
}

func fetchSpec(t *testing.T, h http.Handler) (raw []byte, spec map[string]any) {
	t.Helper()
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, OpenAPIPath, nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("GET %s = %d: %s", OpenAPIPath, rec.Code, rec.Body)
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &spec); err != nil {
		t.Fatal(err)
	}
	return rec.Body.Bytes(), spec
}

func responsesOf(t *testing.T, spec map[string]any, path, method string) map[string]any {
	t.Helper()
	op, _ := spec["paths"].(map[string]any)[path].(map[string]any)[method].(map[string]any)
	if op == nil {
		t.Fatalf("spec has no %s %s", method, path)
	}
	return op["responses"].(map[string]any)
}

// TestDefaultStatusIsServedAndDocumented: core's Operation has no
// DefaultStatus, so Register applies it at runtime and specPatch writes it
// back into the document. An operation without one keeps 200, a handler that
// sets its own Status keeps it, and a DefaultStatus on an output with no
// Status field is refused at registration.
func TestDefaultStatusIsServedAndDocumented(t *testing.T) {
	t.Parallel()
	r := newTestRouter()
	created := op(http.MethodPost, "/created", Public)
	created.DefaultStatus = http.StatusCreated
	accepted := op(http.MethodPost, "/accepted", Public)
	accepted.DefaultStatus = http.StatusAccepted
	for _, err := range []error{
		Register(r, created, statusHandler),
		Register(r, accepted, func(context.Context, *struct{}) (*statusOutput, error) {
			out := &statusOutput{Status: http.StatusTeapot}
			out.Body.Name = "own"
			return out, nil
		}),
		Register(r, op(http.MethodGet, "/plain", Public), statusHandler),
		Register(r, op(http.MethodGet, "/nostatus", Public), func(context.Context, *struct{}) (*noStatusOutput, error) {
			return &noStatusOutput{}, nil
		}),
	} {
		if err != nil {
			t.Fatal(err)
		}
	}
	h := mustBuild(t, r, nil)
	for path, want := range map[string]int{"/created": 201, "/accepted": 418, "/plain": 200, "/nostatus": 200} {
		method := http.MethodGet
		if path == "/created" || path == "/accepted" {
			method = http.MethodPost
		}
		if rec := httptest.NewRecorder(); true {
			h.ServeHTTP(rec, httptest.NewRequest(method, path, nil))
			if rec.Code != want {
				t.Errorf("%s %s = %d, want %d: %s", method, path, rec.Code, want, rec.Body)
			}
		}
	}

	_, spec := fetchSpec(t, h)
	if got := responsesOf(t, spec, "/created", "post"); got["201"] == nil || got["200"] != nil ||
		got["201"].(map[string]any)["description"] != "Created" {
		t.Errorf("POST /created responses = %v, want 201 Created and no 200", got)
	}
	if got := responsesOf(t, spec, "/accepted", "post"); got["202"] == nil || got["200"] != nil {
		t.Errorf("POST /accepted responses = %v, want 202 and no 200", got)
	}
	if got := responsesOf(t, spec, "/plain", "get"); got["200"] == nil {
		t.Errorf("GET /plain responses = %v, want 200", got)
	}

	bad := op(http.MethodPost, "/bad", Public)
	bad.DefaultStatus = http.StatusCreated
	if err := Register(newTestRouter(), bad, func(context.Context, *struct{}) (*noStatusOutput, error) { return &noStatusOutput{}, nil }); err == nil ||
		!strings.Contains(err.Error(), "Status field") {
		t.Errorf("Register with a DefaultStatus and no Status field = %v, want a refusal naming it", err)
	}
}

// TestOrganizationHeaderIsDeclaredOnProjectRoutes: the spec documents the
// Huddle-Organization header on every operation whose path names a project,
// and on no other. TestCommittedOpenAPISpecIsCurrent pins the result in
// ui/openapi.json.
func TestOrganizationHeaderIsDeclaredOnProjectRoutes(t *testing.T) {
	t.Parallel()
	r := newTestRouter()
	read := InProject(projectsRead)
	for _, err := range []error{
		Register(r, op(http.MethodGet, "/api/v1/projects/{projectID}/conversations", read), okHandler),
		Register(r, op(http.MethodGet, "/api/v1/projects", Authenticated), okHandler),
		Register(r, op(http.MethodGet, "/api/v1/orgs/{orgID}", InOrganization(Permission{Resource: Organizations, Verb: Read})), okHandler),
	} {
		if err != nil {
			t.Fatal(err)
		}
	}
	_, spec := fetchSpec(t, mustBuild(t, r, nil))
	paths := spec["paths"].(map[string]any)
	params := func(path string) []any {
		ps, _ := paths[path].(map[string]any)["get"].(map[string]any)["parameters"].([]any)
		return ps
	}
	ps := params("/api/v1/projects/{projectID}/conversations")
	var named []string
	for _, p := range ps {
		pm := p.(map[string]any)
		named = append(named, pm["name"].(string)+" in "+pm["in"].(string))
		if pm["required"] == true {
			t.Errorf("%v is required, want optional", pm["name"])
		}
	}
	if len(ps) != 1 || named[0] != "Huddle-Organization in header" {
		t.Errorf("project route parameters = %v, want the Huddle-Organization header (the handler declares no other)", named)
	}
	for _, p := range []string{"/api/v1/projects", "/api/v1/orgs/{orgID}"} {
		for _, q := range params(p) {
			if q.(map[string]any)["name"] == OrganizationHeader {
				t.Errorf("%s documents the %s header", p, OrganizationHeader)
			}
		}
	}
}

// TestPatchSpecChangesNothingElse: a document with no created status and no
// project route comes out of patchSpec byte for byte as it went in, so the
// patch can only ever change the two things it exists for.
func TestPatchSpecChangesNothingElse(t *testing.T) {
	t.Parallel()
	r := coreserver.NewRouter("t", "0").WithOpenAPIPath(OpenAPIPath)
	if err := coreserver.Register(r, coreserver.Operation{
		OperationID: "plain-thing", Method: http.MethodGet, Path: "/thing", Permission: Public, Tags: []string{"x"}, Summary: "A <thing> & more",
	}, statusHandler); err != nil {
		t.Fatal(err)
	}
	h, err := r.Build(nil)
	if err != nil {
		t.Fatal(err)
	}
	raw, _ := fetchSpec(t, h)
	got, err := patchSpec(raw)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(got, raw) {
		t.Fatalf("patchSpec changed a document it has nothing to restore in:\n got %s\nwant %s", got, raw)
	}
}
