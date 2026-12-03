package client

import (
	"context"
	"encoding/json"
	"errors"
	"reflect"
	"strings"
	"testing"
)

// TestSendMessageProviderMapping: each shape of SendMessageRequest.Provider
// lands on the create's provider_id and model as documented, and Models
// never reaches the wire.
func TestSendMessageProviderMapping(t *testing.T) {
	for name, tc := range map[string]struct {
		p    *Provider
		want map[string]string // provider_id and model only; absent means left out
	}{
		"nil is the project default":          {nil, map[string]string{}},
		"an empty provider is the default":    {&Provider{}, map[string]string{}},
		"a model alone is on the default":     {&Provider{Model: "m1"}, map[string]string{"model": "m1"}},
		"an id and a model":                   {&Provider{ID: testProv, Model: "m1"}, map[string]string{"provider_id": testProv, "model": "m1"}},
		"a name in ID is sent as is":          {&Provider{ID: "Claude", Model: "m1"}, map[string]string{"provider_id": "Claude", "model": "m1"}},
		"a name alone names the provider":     {&Provider{Name: "Claude", Model: "m1"}, map[string]string{"provider_id": "Claude", "model": "m1"}},
		"ID wins over Name":                   {&Provider{ID: testProv, Name: "Claude", Model: "m1"}, map[string]string{"provider_id": testProv, "model": "m1"}},
		"a listed provider's Models are left": {&Provider{ID: testProv, Name: "Claude", Model: "m1", Models: []string{"m1", "m2"}}, map[string]string{"provider_id": testProv, "model": "m1"}},
		"Models ignored with only a Name":     {&Provider{Name: "Claude", Model: "m1", Models: []string{"m2"}}, map[string]string{"provider_id": "Claude", "model": "m1"}},
		"Models ignored with no ID or Name":   {&Provider{Model: "m1", Models: []string{"m2"}}, map[string]string{"model": "m1"}},
	} {
		t.Run(name, func(t *testing.T) {
			f := &fakeServer{routes: map[string]route{
				"POST /api/v1/projects/" + testProject + "/sessions": {status: 201, body: createdJSON()},
			}}
			if _, err := newTestClient(t, f).SendMessage(context.Background(), testProject, SendMessageRequest{Message: "hi", Provider: tc.p}); err != nil {
				t.Fatal(err)
			}
			var body map[string]any
			if err := json.Unmarshal([]byte(f.last().body), &body); err != nil {
				t.Fatal(err)
			}
			got := map[string]string{}
			for _, k := range []string{"provider_id", "model"} {
				if v, ok := body[k]; ok {
					got[k], _ = v.(string)
				}
			}
			if !reflect.DeepEqual(got, tc.want) {
				t.Errorf("provider_id and model = %v, want %v (body %v)", got, tc.want, body)
			}
			if _, ok := body["models"]; ok {
				t.Errorf("body carries models: %v", body)
			}
		})
	}
}

// TestSendMessageNoPromptID: an answer with no prompt id, as a server
// before IMM-2198 sends on a create, is an error wrapping ErrNoPromptID,
// for a new session and for a message to an existing one. The response
// still comes back, naming the session the message reached.
func TestSendMessageNoPromptID(t *testing.T) {
	f := &fakeServer{routes: map[string]route{
		// A pre-IMM-2198 create: the session and no message.
		"POST /api/v1/projects/" + testProject + "/sessions":                           {status: 201, body: `{"session":` + sessionBody("running") + `}`},
		"POST /api/v1/projects/" + testProject + "/sessions/" + testConv + "/messages": {status: 202, body: `{"message":{"n":2}}`},
	}}
	c := newTestClient(t, f)
	for name, req := range map[string]SendMessageRequest{
		"new session":      {Message: "hi"},
		"existing session": {SessionID: testConv, Message: "again"},
	} {
		out, err := c.SendMessage(context.Background(), testProject, req)
		if !errors.Is(err, ErrNoPromptID) {
			t.Errorf("%s: err = %v, want ErrNoPromptID", name, err)
		}
		if out == nil || out.SessionID != testConv || out.PromptID != "" {
			t.Errorf("%s: response = %+v, want session %s and no prompt id", name, out, testConv)
		}
	}
}

// TestProviderDefaultsDecode: a project's default and a providers list's
// default decode into a Provider: a deleted provider as an empty ID with
// the model kept, null as nil, and on the providers list the name of the
// listed provider it names (and no name when none is listed).
func TestProviderDefaultsDecode(t *testing.T) {
	for name, tc := range map[string]struct {
		json string
		want *Provider
	}{
		"set":     {`{"id":"p","default":{"provider_id":"` + testProv + `","model":"m1"}}`, &Provider{ID: testProv, Model: "m1"}},
		"deleted": {`{"id":"p","default":{"provider_id":null,"model":"m1"}}`, &Provider{Model: "m1"}},
		"null":    {`{"id":"p","default":null}`, nil},
		"absent":  {`{"id":"p"}`, nil},
	} {
		var p Project
		if err := json.Unmarshal([]byte(tc.json), &p); err != nil {
			t.Fatalf("project %s: %v", name, err)
		}
		if p.ID != "p" || !reflect.DeepEqual(p.DefaultProvider, tc.want) {
			t.Errorf("project %s: %+v, default %+v, want %+v", name, p, p.DefaultProvider, tc.want)
		}
	}

	list := `{"providers":[{"id":"p1","name":"Claude","models":["m1"]},{"id":"p2","name":"Open","models":["m2"]}],`
	for name, tc := range map[string]struct {
		json string
		want *Provider
	}{
		"named from the list": {list + `"default":{"provider_id":"p2","model":"m2"}}`, &Provider{ID: "p2", Name: "Open", Model: "m2"}},
		"not listed":          {list + `"default":{"provider_id":"p9","model":"m2"}}`, &Provider{ID: "p9", Model: "m2"}},
		"null":                {list + `"default":null}`, nil},
	} {
		var pp ProjectProviders
		if err := json.Unmarshal([]byte(tc.json), &pp); err != nil {
			t.Fatalf("providers %s: %v", name, err)
		}
		if len(pp.Providers) != 2 || !reflect.DeepEqual(pp.DefaultProvider, tc.want) {
			t.Errorf("providers %s: default %+v, want %+v", name, pp.DefaultProvider, tc.want)
		}
	}
}

// TestProviderDefaultsEncode: a Project and a ProjectProviders encode their
// default as the API does, so decoding what they encode gives them back.
func TestProviderDefaultsEncode(t *testing.T) {
	for name, tc := range map[string]struct {
		p    Project
		want string
	}{
		"set":     {Project{ID: "p", DefaultProvider: &Provider{ID: testProv, Name: "ignored", Model: "m1"}}, `{"provider_id":"` + testProv + `","model":"m1"}`},
		"deleted": {Project{ID: "p", DefaultProvider: &Provider{Model: "m1"}}, `{"provider_id":null,"model":"m1"}`},
		"none":    {Project{ID: "p"}, `null`},
	} {
		b, err := json.Marshal(tc.p)
		if err != nil {
			t.Fatal(err)
		}
		var raw map[string]json.RawMessage
		if err := json.Unmarshal(b, &raw); err != nil {
			t.Fatal(err)
		}
		if string(raw["default"]) != tc.want || string(raw["id"]) != `"p"` {
			t.Errorf("%s: %s, want default %s", name, b, tc.want)
		}
		if _, ok := raw["DefaultProvider"]; ok {
			t.Errorf("%s: %s carries DefaultProvider", name, b)
		}
	}

	pp := ProjectProviders{Providers: []Provider{{ID: "p1", Name: "Claude", Models: []string{"m1"}}}, DefaultProvider: &Provider{ID: "p1", Name: "Claude", Model: "m1"}}
	b, err := json.Marshal(pp)
	if err != nil {
		t.Fatal(err)
	}
	want := `{"providers":[{"id":"p1","name":"Claude","models":["m1"]}],"default":{"provider_id":"p1","model":"m1"}}`
	if string(b) != want {
		t.Errorf("providers = %s, want %s", b, want)
	}
	var back ProjectProviders
	if err := json.Unmarshal(b, &back); err != nil || !reflect.DeepEqual(back, pp) {
		t.Errorf("round trip = %+v (%v), want %+v", back, err, pp)
	}
}

// TestProviderWithModel: WithModel copies the provider with the model set,
// leaving the original alone, and on nil is that model on the default
// provider.
func TestProviderWithModel(t *testing.T) {
	listed := Provider{ID: "p1", Name: "Claude", Models: []string{"m1", "m2"}}
	got := listed.WithModel("m2")
	if want := (&Provider{ID: "p1", Name: "Claude", Model: "m2", Models: []string{"m1", "m2"}}); !reflect.DeepEqual(got, want) {
		t.Errorf("WithModel = %+v, want %+v", got, want)
	}
	if listed.Model != "" || got == &listed {
		t.Errorf("WithModel changed or returned the original: %+v", listed)
	}
	if got := (*Provider)(nil).WithModel("m1"); !reflect.DeepEqual(got, &Provider{Model: "m1"}) {
		t.Errorf("nil.WithModel = %+v, want the default provider with m1", got)
	}
}

// TestBuilderProvider: WithProvider keeps a copy, so changing the provider
// afterwards leaves the request alone, and nil is the project default.
func TestBuilderProvider(t *testing.T) {
	p := &Provider{ID: "p1", Model: "m1"}
	b := NewMessage().WithMessage("hi").WithProvider(p)
	p.Model = "changed"
	req, err := b.Build()
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(req.Provider, &Provider{ID: "p1", Model: "m1"}) {
		t.Errorf("Provider = %+v, want p1 and m1 as given", req.Provider)
	}
	req, err = NewMessage().WithMessage("hi").WithProvider(p).WithProvider(nil).ForSession(testConv).Build()
	if err != nil || req.Provider != nil {
		t.Errorf("WithProvider(nil) = %+v, %v, want no provider", req.Provider, err)
	}
}

// TestSessionProviderJSON: a session's provider_id, provider_name and model
// decode into Provider, a deleted provider as an empty ID with the name and
// model kept, and encode back as the API sends them. An activity row,
// which has no provider_id, decodes its name and model the same way.
func TestSessionProviderJSON(t *testing.T) {
	for name, tc := range map[string]struct {
		json string
		want *Provider
		wire string
	}{
		"set":     {`{"id":"s","provider_id":"` + testProv + `","provider_name":"Claude","model":"m1"}`, &Provider{ID: testProv, Name: "Claude", Model: "m1"}, `"` + testProv + `"`},
		"deleted": {`{"id":"s","provider_id":null,"provider_name":"Claude","model":"m1"}`, &Provider{Name: "Claude", Model: "m1"}, `null`},
	} {
		var s Session
		if err := json.Unmarshal([]byte(tc.json), &s); err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if s.ID != "s" || !reflect.DeepEqual(s.Provider, tc.want) {
			t.Errorf("%s: session %+v, provider %+v, want %+v", name, s, s.Provider, tc.want)
		}
		b, err := json.Marshal(s)
		if err != nil {
			t.Fatal(err)
		}
		var raw map[string]json.RawMessage
		if err := json.Unmarshal(b, &raw); err != nil {
			t.Fatal(err)
		}
		if string(raw["provider_id"]) != tc.wire || string(raw["provider_name"]) != `"Claude"` || string(raw["model"]) != `"m1"` {
			t.Errorf("%s: encoded %s", name, b)
		}
		if _, ok := raw["Provider"]; ok {
			t.Errorf("%s: %s carries Provider", name, b)
		}
		var back Session
		if err := json.Unmarshal(b, &back); err != nil || !reflect.DeepEqual(back, s) {
			t.Errorf("%s: round trip = %+v (%v), want %+v", name, back, err, s)
		}
	}

	var a ActivitySession
	if err := json.Unmarshal([]byte(`{"id":"s","provider_name":"Claude","model":"m1"}`), &a); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(a.Provider, &Provider{Name: "Claude", Model: "m1"}) {
		t.Errorf("activity provider = %+v", a.Provider)
	}
	b, err := json.Marshal(a)
	if err != nil {
		t.Fatal(err)
	}
	var back ActivitySession
	if err := json.Unmarshal(b, &back); err != nil || !reflect.DeepEqual(back, a) || strings.Contains(string(b), "provider_id") {
		t.Errorf("activity round trip = %s -> %+v (%v)", b, back, err)
	}
}

// TestUnsetProviderIsNoProvider: a Provider that chooses nothing (empty,
// nil.WithModel(""), or only Models) sends the same body as no provider,
// so with a session id it is accepted like no provider, through Build and
// through SendMessage, while one that chooses anything is ErrNewSessionOnly.
func TestUnsetProviderIsNoProvider(t *testing.T) {
	f := &fakeServer{routes: map[string]route{
		"POST /api/v1/projects/" + testProject + "/sessions/" + testConv + "/messages": {status: 202, body: `{"message":{"n":2,"prompt_id":"p2"}}`},
	}}
	c := newTestClient(t, f)
	for name, p := range map[string]*Provider{
		"empty":           {},
		"nil.WithModel":   (*Provider)(nil).WithModel(""),
		"only its Models": {Models: []string{"m1"}},
	} {
		if _, err := NewMessage().ForSession(testConv).WithMessage("again").WithProvider(p).Build(); err != nil {
			t.Errorf("%s: Build = %v, want no error", name, err)
		}
		if _, err := c.SendMessage(context.Background(), testProject, SendMessageRequest{SessionID: testConv, Message: "again", Provider: p}); err != nil {
			t.Errorf("%s: SendMessage = %v, want no error", name, err)
		}
	}
	for name, p := range map[string]*Provider{
		"an id":   {ID: testProv},
		"a name":  {Name: "Claude"},
		"a model": {Model: "m1"},
	} {
		if _, err := NewMessage().ForSession(testConv).WithMessage("again").WithProvider(p).Build(); !errors.Is(err, ErrNewSessionOnly) {
			t.Errorf("%s: Build = %v, want ErrNewSessionOnly", name, err)
		}
		if _, err := c.SendMessage(context.Background(), testProject, SendMessageRequest{SessionID: testConv, Message: "again", Provider: p}); !errors.Is(err, ErrNewSessionOnly) {
			t.Errorf("%s: SendMessage = %v, want ErrNewSessionOnly", name, err)
		}
	}
}

// TestUnmarshalNullIsNoOp: JSON null leaves a value as it was, as
// encoding/json does for a struct or a string, rather than wiping it.
func TestUnmarshalNullIsNoOp(t *testing.T) {
	p := &Provider{ID: "anthropic", Name: "Anthropic", Model: "m"}
	check := func(name string, v json.Unmarshaler, before func() any) {
		t.Helper()
		was := before()
		if err := json.Unmarshal([]byte(" null "), v); err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if got := before(); !reflect.DeepEqual(got, was) {
			t.Errorf("%s after null = %+v, want %+v", name, got, was)
		}
	}
	s := &Session{ID: "s1", Title: "t", Provider: p.WithModel("m")}
	check("Session", s, func() any { return *s })
	a := &ActivitySession{Provider: &Provider{Name: "Anthropic", Model: "m"}}
	a.ID = "a1"
	check("ActivitySession", a, func() any { return *a })
	pr := &Project{ID: "p1", DefaultProvider: p.WithModel("m")}
	check("Project", pr, func() any { return *pr })
	pp := &ProjectProviders{Providers: []Provider{*p}, DefaultProvider: p.WithModel("m")}
	check("ProjectProviders", pp, func() any { return *pp })
	tc := &TurnCompleted{PromptID: "p2", Failure: FailureStructuredOutputInvalid}
	check("TurnCompleted", tc, func() any { return *tc })
	e := Enum("RUNNING")
	check("Enum", &e, func() any { return e })

	// Through a field, as a response decodes it.
	var d SessionDetail
	d.Session = *s
	if err := json.Unmarshal([]byte(`{"session":null}`), &d); err != nil || !reflect.DeepEqual(d.Session, *s) {
		t.Errorf("SessionDetail with a null session = %+v, %v; want the session kept", d.Session, err)
	}
}
