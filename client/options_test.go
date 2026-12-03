package client

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"sync"
	"testing"
)

// TestListProjects: ListProjects is GET /api/v1/projects and decodes each
// project, its slug included.
func TestListProjects(t *testing.T) {
	f := &fakeServer{routes: map[string]route{
		"GET /api/v1/projects": {status: 200, body: `{"projects":[{"id":"` + testProject + `","slug":"acme-app","name":"Role Up","created_by":"sub-1",` +
			`"allowed_providers":[{"provider_id":"` + testProv + `","models":null}],"created_at":"2026-11-12T09:30:00Z","updated_at":"2026-11-12T09:30:00Z"}]}`},
	}}
	c := newTestClient(t, f)
	ps, err := c.ListProjects(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if len(ps) != 1 {
		t.Fatalf("projects = %+v", ps)
	}
	p := ps[0]
	if p.ID != testProject || p.Slug != "acme-app" || p.Name != "Role Up" || p.CreatedBy != "sub-1" || !p.CreatedAt.Equal(testTime) {
		t.Errorf("project = %+v", p)
	}
	if r := f.last(); r.method != http.MethodGet || r.path != "/api/v1/projects" {
		t.Errorf("request = %s %s", r.method, r.path)
	}

	f.routes["GET /api/v1/projects"] = route{status: 403, body: `{"status":403,"detail":"nope"}`}
	var apiErr *APIError
	if _, err := c.ListProjects(context.Background()); !errors.As(err, &apiErr) || apiErr.Status != 403 {
		t.Errorf("err = %v, want a 403 APIError", err)
	}
}

// TestListProjectProviders: ListProjectProviders is GET .../providers and
// decodes each choice and the default; a project's own default decodes on
// ListProjects too, a deleted provider as a nil id.
func TestListProjectProviders(t *testing.T) {
	f := &fakeServer{routes: map[string]route{
		"GET /api/v1/projects/acme-app/providers": {status: 200, body: `{"providers":[{"id":"` + testProv + `","name":"Claude","models":["m1"]},` +
			`{"id":"p2","name":"Open","models":[]}],"default":{"provider_id":"` + testProv + `","model":"m1"}}`},
		"GET /api/v1/projects": {status: 200, body: `{"projects":[{"id":"` + testProject + `","slug":"acme-app","default":{"provider_id":null,"model":"m1"}}]}`},
	}}
	c := newTestClient(t, f)
	got, err := c.ListProjectProviders(context.Background(), "acme-app")
	if err != nil {
		t.Fatal(err)
	}
	if r := f.last(); r.method != http.MethodGet || r.path != "/api/v1/projects/acme-app/providers" {
		t.Errorf("request = %s %s", r.method, r.path)
	}
	if len(got.Providers) != 2 || got.Providers[0].ID != testProv || got.Providers[0].Name != "Claude" ||
		fmt.Sprint(got.Providers[0].Models) != "[m1]" || got.Providers[1].Models == nil || len(got.Providers[1].Models) != 0 {
		t.Errorf("providers = %+v", got.Providers)
	}
	if d := got.DefaultProvider; !reflect.DeepEqual(d, &Provider{ID: testProv, Name: "Claude", Model: "m1"}) {
		t.Errorf("default = %+v", got.DefaultProvider)
	}
	ps, err := c.ListProjects(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if d := ps[0].DefaultProvider; !reflect.DeepEqual(d, &Provider{Model: "m1"}) {
		t.Errorf("project default = %+v, want an empty ID and m1", d)
	}

	f.routes["GET /api/v1/projects/acme-app/providers"] = route{status: 403, body: `{"status":403,"detail":"nope"}`}
	var apiErr *APIError
	if _, err := c.ListProjectProviders(context.Background(), "acme-app"); !errors.As(err, &apiErr) || apiErr.Status != 403 {
		t.Errorf("err = %v, want a 403 APIError", err)
	}
}

// TestNewSessionLeavesOutTheDefault: a new session's nil Provider leaves
// provider_id and model out of the body, so the server uses the project
// default.
func TestNewSessionLeavesOutTheDefault(t *testing.T) {
	f := &fakeServer{routes: map[string]route{
		"POST /api/v1/projects/acme-app/sessions": {status: 201, body: createdJSON()},
	}}
	c := newTestClient(t, f)
	if _, err := c.SendMessage(context.Background(), "acme-app", SendMessageRequest{Message: "hi"}); err != nil {
		t.Fatal(err)
	}
	if body := f.last().body; strings.Contains(body, "provider_id") || strings.Contains(body, "model") {
		t.Errorf("body = %s, want no provider_id or model", body)
	}
}

// TestProjectSlugInPath: a slug goes into the path as the id would.
func TestProjectSlugInPath(t *testing.T) {
	f := &fakeServer{routes: map[string]route{
		"GET /api/v1/projects/acme-app/sessions": {status: 200, body: `{"sessions":[]}`},
	}}
	c := newTestClient(t, f)
	if _, err := c.ListSessions(context.Background(), "acme-app", 0, 0); err != nil {
		t.Fatal(err)
	}
}

// TestWithHostAndHeader: WithHost sets every request's Host and WithHeader
// adds its headers (repeated values kept), Stream's polls included;
// WithToken's Authorization wins over one given as a header; a Client
// without the options sends neither.
func TestWithHostAndHeader(t *testing.T) {
	var mu sync.Mutex
	type seen struct {
		host, auth string
		id         []string
		secret     string
	}
	var got []seen
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		got = append(got, seen{host: r.Host, auth: r.Header.Get("Authorization"), id: r.Header.Values("Cf-Access-Client-Id"), secret: r.Header.Get("CF-Access-Client-Secret")})
		mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		if strings.HasSuffix(r.URL.Path, "/events") {
			io.WriteString(w, `{"events":[{"seq":1,"kind":"message"}],"next_after_seq":1}`)
			return
		}
		io.WriteString(w, `{"projects":[]}`)
	}))
	t.Cleanup(srv.Close)

	c := New(srv.URL, nil, WithHost("huddle.example.com"), WithHeader("CF-Access-Client-Id", "id-1"),
		WithHeader("CF-Access-Client-Id", "id-2"), WithHeader("CF-Access-Client-Secret", "s3cret"),
		WithHeader("Authorization", "Basic nope"), WithToken(testToken))
	if _, err := c.ListProjects(context.Background()); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	<-c.Stream(ctx, testProject, testConv, 0)
	cancel()

	mu.Lock()
	all := append([]seen(nil), got...)
	mu.Unlock()
	if len(all) < 2 {
		t.Fatalf("requests = %d, want the list and a stream poll", len(all))
	}
	for i, s := range all {
		if s.host != "huddle.example.com" || s.auth != "Bearer "+testToken || strings.Join(s.id, ",") != "id-1,id-2" || s.secret != "s3cret" {
			t.Errorf("request %d = %+v", i, s)
		}
	}

	// Its own server, so a Stream poll still in flight above cannot land
	// in this check.
	var plainSeen *http.Request
	plainSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		plainSeen = r.Clone(context.Background())
		io.WriteString(w, `{"projects":[]}`)
	}))
	t.Cleanup(plainSrv.Close)
	if _, err := New(plainSrv.URL, nil).ListProjects(context.Background()); err != nil {
		t.Fatal(err)
	}
	if r := plainSeen; r.Host != strings.TrimPrefix(plainSrv.URL, "http://") || r.Header.Get("Authorization") != "" ||
		r.Header.Get("CF-Access-Client-Id") != "" || r.Header.Get("CF-Access-Client-Secret") != "" {
		t.Errorf("plain client request host %q headers %v, want the URL's host and no extra headers", r.Host, r.Header)
	}
}

// TestHeaderValuesNeverInFormatOrErrors: a WithHeader value, like the
// token, is in no fmt rendering of the Client and no error.
func TestHeaderValuesNeverInFormatOrErrors(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(403)
		io.WriteString(w, `{"status":403,"detail":"denied"}`)
	}))
	t.Cleanup(srv.Close)
	c := New(srv.URL, nil, WithHeader("CF-Access-Client-Secret", "s3cret-value"), WithHost("h.example.com"))
	_, err := c.ListProjects(context.Background())
	if err == nil {
		t.Fatal("expected an error")
	}
	for _, s := range []string{err.Error(), fmt.Sprintf("%+v %#v %v", c, *c, err)} {
		if strings.Contains(s, "s3cret-value") {
			t.Errorf("header value leaked: %s", s)
		}
	}
}

// TestAPIErrorFieldErrors: a problem body's errors are kept and printed as
// location: message after the detail; the body's value is dropped, so a
// value the server echoed (here the token) cannot reach the error.
func TestAPIErrorFieldErrors(t *testing.T) {
	body := `{"status":422,"title":"Unprocessable Entity","detail":"validation failed","errors":[` +
		`{"message":"expected string to be RFC 4122 uuid","location":"body.provider_id","value":"` + testToken + `"},` +
		`{"message":"expected length >= 1","location":"body.model"},` +
		`{"message":"something general"}]}`
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/problem+json")
		w.WriteHeader(422)
		io.WriteString(w, body)
	}))
	t.Cleanup(srv.Close)
	c := New(srv.URL, nil, WithToken(testToken))
	_, err := c.SendMessage(context.Background(), "acme-app", SendMessageRequest{Provider: &Provider{ID: "Claude", Model: "m"}, Message: "hi"})
	var apiErr *APIError
	if !errors.As(err, &apiErr) {
		t.Fatalf("err = %T %v", err, err)
	}
	want := "validation failed: body.provider_id: expected string to be RFC 4122 uuid; body.model: expected length >= 1; something general"
	if got := err.Error(); got != want {
		t.Errorf("Error() = %q, want %q", got, want)
	}
	if len(apiErr.Errors) != 3 || apiErr.Errors[0] != (ErrorDetail{Message: "expected string to be RFC 4122 uuid", Location: "body.provider_id"}) {
		t.Errorf("Errors = %+v", apiErr.Errors)
	}
	secretPart := strings.TrimPrefix(testToken, "hgo_")
	if s := fmt.Sprintf("%v %+v %#v", err, apiErr, apiErr); strings.Contains(s, secretPart) {
		t.Errorf("the echoed value reached the error: %s", s)
	}
}

// TestAPIErrorWithoutDetail: no detail and no errors falls back to the
// status text; errors with no detail follow the status text.
func TestAPIErrorWithoutDetail(t *testing.T) {
	cases := map[string]struct{ body, want string }{
		"empty":       {`{}`, "Unprocessable Entity"},
		"not json":    {`oops`, "Unprocessable Entity"},
		"errors only": {`{"errors":[{"message":"m","location":"l"}]}`, "Unprocessable Entity: l: m"},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			if got := apiErrorFrom(422, []byte(tc.body)).Error(); got != tc.want {
				t.Errorf("Error() = %q, want %q", got, tc.want)
			}
		})
	}
}

// TestWithOrganization: every request, Stream's polls included, carries
// the Huddle-Organization header WithOrganization names; a Client without
// it, or with an empty one, sends none.
func TestWithOrganization(t *testing.T) {
	serve := func() (*httptest.Server, func() []string) {
		var mu sync.Mutex
		var got []string
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			mu.Lock()
			got = append(got, strings.Join(r.Header.Values(OrganizationHeader), ","))
			mu.Unlock()
			w.Header().Set("Content-Type", "application/json")
			if strings.HasSuffix(r.URL.Path, "/events") {
				io.WriteString(w, `{"events":[{"seq":1,"kind":"message"}],"next_after_seq":1}`)
				return
			}
			io.WriteString(w, `{"projects":[]}`)
		}))
		t.Cleanup(srv.Close)
		return srv, func() []string { mu.Lock(); defer mu.Unlock(); return append([]string(nil), got...) }
	}
	srv, seen := serve()
	c := New(srv.URL, nil, WithOrganization("acme"), WithToken(testToken))
	if _, err := c.ListProjects(context.Background()); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	<-c.Stream(ctx, "web", testConv, 0)
	cancel()
	got := seen()
	if len(got) < 2 {
		t.Fatalf("requests = %d, want the list and a stream poll", len(got))
	}
	for i, h := range got {
		if h != "acme" {
			t.Errorf("request %d: %s = %q, want acme", i, OrganizationHeader, h)
		}
	}
	// Its own server, so a Stream poll still in flight cannot land here.
	plainSrv, plainSeen := serve()
	for _, plain := range []*Client{New(plainSrv.URL, nil), New(plainSrv.URL, nil, WithOrganization(""))} {
		if _, err := plain.ListProjects(context.Background()); err != nil {
			t.Fatal(err)
		}
	}
	for _, h := range plainSeen() {
		if h != "" {
			t.Errorf("a Client without WithOrganization sent %s %q", OrganizationHeader, h)
		}
	}
}
