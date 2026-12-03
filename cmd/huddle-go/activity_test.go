package main

import (
	"encoding/json"
	"net/http"
	"sort"
	"strings"
	"testing"

	"github.com/andrewmyhre/huddle/server"
)

// TestActivityCountsRoute: GET /api/v1/activity/counts (IMM-2252) is
// registered with ActivityCounts: Read, checked globally (so only an Admin
// passes, and the guard refuses every project token on a global route).
func TestActivityCountsRoute(t *testing.T) {
	router, err := newRouter(deps{sessions: sessionsOf{}, authorizer: grantsOnly{}, sessionAPI: server.NewSessionAPI(nil, nil, nil)})
	if err != nil {
		t.Fatal(err)
	}
	for _, r := range router.Routes() {
		if r.OperationID != "get-activity-counts" {
			continue
		}
		want := server.Permission{Resource: server.ActivityCounts, Verb: server.Read}
		if r.Method != http.MethodGet || r.Path != "/api/v1/activity/counts" || r.Permission != want {
			t.Errorf("get-activity-counts = %+v, want GET /api/v1/activity/counts with %+v", r, want)
		}
		return
	}
	t.Error("get-activity-counts is not registered")
}

// TestActivityCountsSchemaHasNoContentFields is the spec half of "no
// content reaches a caller who may not read it": every property that can
// appear in the counts response, through every reference, is one of the
// organization's identity, the counts or as_of. A new field, say a title or
// a session id, fails here until its access rule has been thought about.
func TestActivityCountsSchemaHasNoContentFields(t *testing.T) {
	spec, err := openAPISpec()
	if err != nil {
		t.Fatal(err)
	}
	var doc struct {
		Paths map[string]map[string]struct {
			Responses map[string]json.RawMessage `json:"responses"`
		} `json:"paths"`
		Components struct {
			Schemas map[string]json.RawMessage `json:"schemas"`
		} `json:"components"`
	}
	if err := json.Unmarshal(spec, &doc); err != nil {
		t.Fatal(err)
	}
	props := map[string]bool{}
	seen := map[string]bool{}
	var walk func(v any)
	walk = func(v any) {
		switch x := v.(type) {
		case map[string]any:
			if ref, ok := x["$ref"].(string); ok {
				name := strings.TrimPrefix(ref, "#/components/schemas/")
				if !seen[name] {
					seen[name] = true
					var s any
					if err := json.Unmarshal(doc.Components.Schemas[name], &s); err != nil {
						t.Fatalf("schema %s: %v", name, err)
					}
					walk(s)
				}
			}
			if p, ok := x["properties"].(map[string]any); ok {
				for k := range p {
					props[k] = true
				}
			}
			for _, c := range x {
				walk(c)
			}
		case []any:
			for _, c := range x {
				walk(c)
			}
		}
	}
	op, ok := doc.Paths["/api/v1/activity/counts"]["get"]
	if !ok {
		t.Fatal("the counts route is not in the spec")
	}
	// Only the success response: the error body is the shared problem model.
	var ok200 any
	if err := json.Unmarshal(op.Responses["200"], &ok200); err != nil {
		t.Fatal(err)
	}
	walk(ok200)
	var got []string
	for k := range props {
		got = append(got, k)
	}
	sort.Strings(got)
	const want = "as_of,attention,counts,failed,id,idle,interrupted,lost,name,organizations,queued,running,slug,stopped,stopping,waiting"
	if strings.Join(got, ",") != want {
		t.Errorf("response properties = %v, want %s", got, want)
	}
}
