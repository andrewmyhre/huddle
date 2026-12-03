package client

import (
	"context"
	"net/http"
	"reflect"
	"testing"
	"time"
)

const activityBody = `{"sessions":[{"id":"` + testConv + `","organization":{"id":"o1","slug":"org-a","name":"Org A"},` +
	`"project":{"id":"` + testProject + `","slug":"web","name":"Web"},"title":"t","status":"running","state":"waiting",` +
	`"waiting":true,"attention":true,"lost":false,"detail":"Bash: go test ./...","provider_name":"Claude","model":"m","image_id":"i1","image_name":"golang","branch":"feat/x","created_by":"sub-1",` +
	`"created_at":"2026-11-12T09:30:00Z","updated_at":"2026-11-12T09:30:00Z","state_since":"2026-11-12T09:31:00Z",` +
	`"sub_agents":[{"id":"s1","parent_id":"main","name":"Explore","model":"h","state":"waiting","waiting":true,"detail":"Bash: pnpm test --run","state_since":"2026-11-12T09:30:30Z"}]}]}`

// TestListActivity: every filter field becomes its query parameter, and
// the rows decode whole.
func TestListActivity(t *testing.T) {
	f := &fakeServer{routes: map[string]route{"GET /api/v1/activity": {status: 200, body: activityBody}}}
	c := newTestClient(t, f)
	since := time.Date(2026, 11, 12, 9, 0, 0, 0, time.FixedZone("x", 3600))
	got, err := c.ListActivity(context.Background(), ActivityFilter{
		Statuses: []string{"failed", "stopped"}, OrganizationID: "o1", ProjectID: testProject, SessionID: "s9",
		Model: "qwen3.8:27b", UpdatedSince: since, Limit: 20, Offset: 40,
	})
	if err != nil {
		t.Fatal(err)
	}
	r := f.last()
	want := map[string][]string{
		"status": {"failed,stopped"}, "organization_id": {"o1"}, "project_id": {testProject}, "session_id": {"s9"},
		"model": {"qwen3.8:27b"}, "updated_since": {"2026-11-12T08:00:00Z"}, "limit": {"20"}, "offset": {"40"},
	}
	if r.method != http.MethodGet || !reflect.DeepEqual(r.query, want) {
		t.Fatalf("%s query = %v, want %v", r.method, r.query, want)
	}
	if len(got) != 1 {
		t.Fatalf("sessions = %+v", got)
	}
	s := got[0]
	if s.Organization.Slug != "org-a" || s.Project.Name != "Web" || !s.Waiting || s.State != "waiting" ||
		s.Detail != "Bash: go test ./..." || !s.StateSince.Equal(testTime.Add(time.Minute)) ||
		!s.Attention || len(s.SubAgents) != 1 || s.SubAgents[0].State != "waiting" || !s.SubAgents[0].Waiting ||
		s.SubAgents[0].Detail != "Bash: pnpm test --run" || s.SubAgents[0].ParentID != "main" ||
		!reflect.DeepEqual(s.Provider, &Provider{Name: "Claude", Model: "m"}) || s.ImageID != "i1" || s.ImageName != "golang" || s.Branch != "feat/x" {
		t.Fatalf("session = %+v", s)
	}
}

// TestListActivityZeroFilter sends no query at all, so the server's
// defaults (the live sessions, the first page) apply.
func TestListActivityZeroFilter(t *testing.T) {
	f := &fakeServer{routes: map[string]route{"GET /api/v1/activity": {status: 200, body: `{"sessions":[]}`}}}
	c := newTestClient(t, f)
	got, err := c.ListActivity(context.Background(), ActivityFilter{})
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 0 || len(f.last().query) != 0 {
		t.Fatalf("sessions %v, query %v", got, f.last().query)
	}
}
