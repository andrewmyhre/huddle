package server

import (
	"context"
	"encoding/json"
	harnessv1 "github.com/andrewmyhre/huddle/harness/gen/harnessv1"
	"go.uber.org/zap"
	"net/http"
	"net/http/httptest"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/andrewmyhre/huddle/db/sqlc"
)

// memCaps is an in-memory capStore.
type memCaps struct {
	mu   sync.Mutex
	rows map[string]sqlc.ProviderModelCapability
}

func capKey(id pgtype.UUID, m string) string { return uuidString(id) + "/" + m }

func (m *memCaps) GetModelCapability(_ context.Context, a sqlc.GetModelCapabilityParams) (sqlc.ProviderModelCapability, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	r, ok := m.rows[capKey(a.ProviderID, a.Model)]
	if !ok {
		return r, pgx.ErrNoRows
	}
	return r, nil
}
func (m *memCaps) ListModelCapabilitiesOfOrganization(context.Context, pgtype.UUID) ([]sqlc.ProviderModelCapability, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	var out []sqlc.ProviderModelCapability
	for _, r := range m.rows {
		out = append(out, r)
	}
	return out, nil
}
func (m *memCaps) ListModelCapabilitiesOfProvider(_ context.Context, id pgtype.UUID) ([]sqlc.ProviderModelCapability, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	var out []sqlc.ProviderModelCapability
	for _, r := range m.rows {
		if r.ProviderID == id {
			out = append(out, r)
		}
	}
	return out, nil
}
func (m *memCaps) UpsertModelCapability(_ context.Context, a sqlc.UpsertModelCapabilityParams) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.rows == nil {
		m.rows = map[string]sqlc.ProviderModelCapability{}
	}
	m.rows[capKey(a.ProviderID, a.Model)] = sqlc.ProviderModelCapability{ProviderID: a.ProviderID, Model: a.Model, Images: a.Images, Pdfs: a.Pdfs, Source: a.Source}
	return nil
}
func (m *memCaps) DeleteModelCapability(_ context.Context, a sqlc.DeleteModelCapabilityParams) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	delete(m.rows, capKey(a.ProviderID, a.Model))
	return nil
}
func (m *memCaps) DeleteModelCapabilitiesOfProvider(_ context.Context, id pgtype.UUID) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	for k, r := range m.rows {
		if r.ProviderID == id {
			delete(m.rows, k)
		}
	}
	return nil
}

// modelCapRig is a provider API over a fake upstream: hits counts requests by
// "METHOD path".
type modelCapRig struct {
	api  *ProviderAPI
	st   *memCaps
	row  sqlc.Provider
	srv  *httptest.Server
	mu   sync.Mutex
	hits map[string]int
}

func newModelCapRig(t *testing.T, kind ProviderKind, h http.HandlerFunc) *modelCapRig {
	t.Helper()
	r := &modelCapRig{st: &memCaps{}, hits: map[string]int{}}
	r.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		r.mu.Lock()
		r.hits[req.Method+" "+req.URL.Path]++
		r.mu.Unlock()
		h(w, req)
	}))
	t.Cleanup(r.srv.Close)
	r.api = NewProviderAPI(nil, nil, nil)
	r.api.client = r.srv.Client()
	r.api.caps = r.st
	id, _ := newUUID()
	r.row = sqlc.Provider{ID: id, Kind: string(kind), BaseUrl: r.srv.URL + "/v1"}
	return r
}

func (r *modelCapRig) hit(k string) int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.hits[k]
}

func (r *modelCapRig) total() int {
	r.mu.Lock()
	defer r.mu.Unlock()
	n := 0
	for _, v := range r.hits {
		n += v
	}
	return n
}

func wantCaps(t *testing.T, got ModelCaps, images, pdfs CapState) {
	t.Helper()
	if got.Images != images || got.PDFs != pdfs {
		t.Fatalf("caps = %+v, want images %s pdfs %s", got, images, pdfs)
	}
}

func TestStaticKindsNeedNoCall(t *testing.T) {
	for kind, want := range map[ProviderKind]ModelCaps{
		KindAnthropicAPIKey: {Images: CapYes, PDFs: CapYes},
		KindDeepSeek:        {Images: CapNo, PDFs: CapNo},
	} {
		r := newModelCapRig(t, kind, func(http.ResponseWriter, *http.Request) {})
		got := r.api.ModelCapabilities(context.Background(), r.row, nil, "m", true)
		wantCaps(t, got, want.Images, want.PDFs)
		// Fixed by the kind alone: with no probe allowed and nothing stored.
		r.api.caps = nil
		wantCaps(t, r.api.ModelCapabilities(context.Background(), r.row, nil, "m", false), want.Images, want.PDFs)
		if r.total() != 0 {
			t.Fatalf("%s made %d calls", kind, r.total())
		}
	}
}

func TestLiteLLMDetector(t *testing.T) {
	r := newModelCapRig(t, KindLiteLLM, func(w http.ResponseWriter, req *http.Request) {
		if req.Header.Get("Authorization") != "Bearer k" {
			http.Error(w, "no", 401)
			return
		}
		_, _ = w.Write([]byte(`{"data":[
		 {"model_name":"vis","model_info":{"supports_vision":true,"supports_pdf_input":true}},
		 {"model_name":"txt","model_info":{"supports_vision":false,"supports_pdf_input":false}},
		 {"model_name":"vagueimg","model_info":{"supports_vision":null}},
		 {"model_name":"dual","model_info":{"supports_vision":false}},
		 {"model_name":"dual","model_info":{"supports_vision":true}}]}`))
	})
	ctx := context.Background()
	for _, c := range []struct {
		m        string
		img, pdf CapState
	}{
		{"vis", CapYes, CapYes}, {"txt", CapNo, CapNo}, {"vagueimg", CapUnknown, CapUnknown},
		{"dual", CapYes, CapUnknown}, {"absent", CapUnknown, CapUnknown},
	} {
		wantCaps(t, r.api.newProbe(r.row, []byte("k")).detect(ctx, c.m), c.img, c.pdf)
	}
	// One /model/info read serves a whole batch.
	before := r.hit("GET /model/info")
	p := r.api.newProbe(r.row, []byte("k"))
	p.detect(ctx, "vis")
	p.detect(ctx, "txt")
	if got := r.hit("GET /model/info") - before; got != 1 {
		t.Fatalf("/model/info read %d times for one batch", got)
	}
	// A failing upstream is unknown, not an error.
	wantCaps(t, r.api.newProbe(r.row, []byte("wrong")).detect(ctx, "vis"), CapUnknown, CapUnknown)
}

func TestOllamaDetector(t *testing.T) {
	r := newModelCapRig(t, KindOllama, func(w http.ResponseWriter, req *http.Request) {
		var b struct{ Model string }
		_ = decodeJSON(req, &b)
		switch b.Model {
		case "llava":
			_, _ = w.Write([]byte(`{"capabilities":["completion","vision"]}`))
		case "llama":
			_, _ = w.Write([]byte(`{"capabilities":["completion"]}`))
		case "old":
			_, _ = w.Write([]byte(`{"details":{}}`))
		default:
			http.NotFound(w, req)
		}
	})
	ctx := context.Background()
	wantCaps(t, r.api.newProbe(r.row, nil).detect(ctx, "llava"), CapYes, CapNo)
	wantCaps(t, r.api.newProbe(r.row, nil).detect(ctx, "llama"), CapNo, CapNo)
	wantCaps(t, r.api.newProbe(r.row, nil).detect(ctx, "old"), CapUnknown, CapUnknown)
	wantCaps(t, r.api.newProbe(r.row, nil).detect(ctx, "gone"), CapUnknown, CapUnknown)
	if r.hit("POST /api/show") != 4 {
		t.Fatalf("api/show hits = %d", r.hit("POST /api/show"))
	}
}

// llamaSwap is a fake llama-swap: running lists the models it holds.
func llamaSwap(running string, vision map[string]bool) http.HandlerFunc {
	return func(w http.ResponseWriter, req *http.Request) {
		switch {
		case req.URL.Path == "/running":
			_, _ = w.Write([]byte(running))
		case len(req.URL.Path) > 10 && req.URL.Path[:10] == "/upstream/":
			for m, v := range vision {
				if req.URL.Path == "/upstream/"+m+"/props" {
					if v {
						_, _ = w.Write([]byte(`{"modalities":{"vision":true}}`))
					} else {
						_, _ = w.Write([]byte(`{"modalities":{"vision":false,"video":false,"audio":false}}`))
					}
					return
				}
			}
			http.NotFound(w, req)
		default:
			http.NotFound(w, req)
		}
	}
}

func TestLlamaSwapDoesNotProbeAModelThatIsNotRunning(t *testing.T) {
	r := newModelCapRig(t, KindOpenAICompatible, llamaSwap(
		`{"running":[{"model":"loaded","state":"ready"},{"model":"booting","state":"starting"}]}`,
		map[string]bool{"loaded": false, "idle": true, "booting": true}))
	ctx := context.Background()
	p := r.api.newProbe(r.row, nil)
	wantCaps(t, p.detect(ctx, "loaded"), CapNo, CapNo)
	wantCaps(t, p.detect(ctx, "idle"), CapUnknown, CapUnknown)
	wantCaps(t, p.detect(ctx, "booting"), CapUnknown, CapUnknown)
	if n := r.hit("GET /upstream/idle/props") + r.hit("GET /upstream/booting/props"); n != 0 {
		t.Fatalf("probed a model that is not running: %d requests", n)
	}
	if r.hit("GET /upstream/loaded/props") != 1 {
		t.Fatalf("the running model was probed %d times", r.hit("GET /upstream/loaded/props"))
	}
	if r.hit("GET /running") != 1 {
		t.Fatalf("/running read %d times for a batch", r.hit("GET /running"))
	}
}

func TestLlamaSwapRunningVision(t *testing.T) {
	r := newModelCapRig(t, KindOpenAICompatible, llamaSwap(`{"running":[{"model":"v","state":"ready"}]}`, map[string]bool{"v": true}))
	wantCaps(t, r.api.newProbe(r.row, nil).detect(context.Background(), "v"), CapYes, CapNo)
}

func TestPlainLlamaServerReadsProps(t *testing.T) {
	r := newModelCapRig(t, KindOpenAICompatible, func(w http.ResponseWriter, req *http.Request) {
		if req.URL.Path == "/props" {
			_, _ = w.Write([]byte(`{"modalities":{"vision":true}}`))
			return
		}
		http.NotFound(w, req)
	})
	wantCaps(t, r.api.newProbe(r.row, nil).detect(context.Background(), "any"), CapYes, CapNo)
}

func TestUnknownOpenAIServerIsUnknown(t *testing.T) {
	r := newModelCapRig(t, KindOpenAICompatible, func(w http.ResponseWriter, req *http.Request) { http.NotFound(w, req) })
	wantCaps(t, r.api.newProbe(r.row, nil).detect(context.Background(), "any"), CapUnknown, CapUnknown)
	// A props body without modalities (an older llama-server) is unknown too.
	r2 := newModelCapRig(t, KindOpenAICompatible, func(w http.ResponseWriter, req *http.Request) {
		if req.URL.Path == "/props" {
			_, _ = w.Write([]byte(`{"default_generation_settings":{}}`))
			return
		}
		http.NotFound(w, req)
	})
	wantCaps(t, r2.api.newProbe(r2.row, nil).detect(context.Background(), "any"), CapUnknown, CapUnknown)
}

func TestCacheAndDetectFlag(t *testing.T) {
	r := newModelCapRig(t, KindOpenAICompatible, llamaSwap(`{"running":[{"model":"v","state":"ready"}]}`, map[string]bool{"v": false}))
	ctx := context.Background()
	// detect=false never touches the network or stores anything.
	wantCaps(t, r.api.ModelCapabilities(ctx, r.row, nil, "v", false), CapUnknown, CapUnknown)
	if r.total() != 0 {
		t.Fatalf("detect=false made %d calls", r.total())
	}
	wantCaps(t, r.api.ModelCapabilities(ctx, r.row, nil, "v", true), CapNo, CapNo)
	n := r.total()
	wantCaps(t, r.api.ModelCapabilities(ctx, r.row, nil, "v", true), CapNo, CapNo)
	wantCaps(t, r.api.ModelCapabilities(ctx, r.row, nil, "v", false), CapNo, CapNo)
	if r.total() != n {
		t.Fatalf("a cached answer made %d more calls", r.total()-n)
	}
	// An unknown answer is not stored, so the next use asks again.
	wantCaps(t, r.api.ModelCapabilities(ctx, r.row, nil, "idle", true), CapUnknown, CapUnknown)
	if len(r.st.rows) != 1 {
		t.Fatalf("stored %d rows, want only the known one", len(r.st.rows))
	}
}

func TestMarkModelNoImagesAndRefresh(t *testing.T) {
	r := newModelCapRig(t, KindOpenAICompatible, llamaSwap(`{"running":[]}`, nil))
	ctx := context.Background()
	if err := r.api.MarkModelNoImages(ctx, r.row.ID, "m"); err != nil {
		t.Fatal(err)
	}
	wantCaps(t, r.api.ModelCapabilities(ctx, r.row, nil, "m", false), CapNo, CapUnknown)
	if r.st.rows[capKey(r.row.ID, "m")].Source != capSourceError {
		t.Fatal("the mark is not marked as learned from an error")
	}
	// A refresh that cannot tell (not running) keeps a detected answer...
	r.api.saveCaps(ctx, r.row.ID, "d", ModelCaps{Images: CapYes, PDFs: CapNo}, capSourceDetected)
	views := r.api.RefreshModelCapabilities(ctx, r.row, nil, []string{"m", "n", "d"})
	// ...but clears one learned from an error, so a false no is recoverable.
	if views[0].Images != "unknown" || views[0].Source != "none" || views[1].Source != "none" || views[2].Images != "yes" || views[2].Source != "detected" {
		t.Fatalf("views = %+v", views)
	}
	wantCaps(t, r.api.ModelCapabilities(ctx, r.row, nil, "m", false), CapUnknown, CapUnknown)
	if err := r.api.MarkModelNoImages(ctx, r.row.ID, "m"); err != nil {
		t.Fatal(err)
	}
	// Saving the provider drops what was stored.
	r.api.ForgetModelCapabilities(ctx, r.row.ID)
	wantCaps(t, r.api.ModelCapabilities(ctx, r.row, nil, "m", false), CapUnknown, CapUnknown)
	if err := r.api.MarkModelNoImages(ctx, pgtype.UUID{}, "m"); err == nil {
		t.Fatal("an invalid provider id was marked")
	}
}

func TestInlineFromOverrideOnlyForUnknown(t *testing.T) {
	for _, c := range []struct {
		name     string
		caps     ModelCaps
		override bool
		want     inlineSupport
	}{
		{"unknown follows a true override", unknownCaps, true, inlineSupport{true, true}},
		{"unknown follows a false override", unknownCaps, false, inlineSupport{false, false}},
		{"a known no beats a true override", ModelCaps{CapNo, CapNo}, true, inlineSupport{false, false}},
		{"a known yes beats a false override", ModelCaps{CapYes, CapYes}, false, inlineSupport{true, true}},
		{"images and pdfs decide apart", ModelCaps{CapYes, CapNo}, true, inlineSupport{true, false}},
	} {
		if got := inlineFrom(c.caps, c.override); got != c.want {
			t.Errorf("%s: got %+v want %+v", c.name, got, c.want)
		}
	}
	s := inlineSupport{images: true, pdfs: false}
	if !s.takes("image/png") || s.takes("application/pdf") {
		t.Fatal("takes does not split images from PDFs")
	}
}

func TestInlineSupportNeverSendsABlockToAModelKnownNotToTakeIt(t *testing.T) {
	r := newModelCapRig(t, KindOpenAICompatible, llamaSwap(`{"running":[{"model":"v","state":"ready"}]}`, map[string]bool{"v": false}))
	r.row.InlineAttachments = true // the override says yes
	got := r.api.InlineSupport(context.Background(), r.row, nil, "v", true)
	if got.images || got.pdfs {
		t.Fatalf("support = %+v for a model detected as taking no images", got)
	}
	// Not running: unknown, so the override decides.
	got = r.api.InlineSupport(context.Background(), r.row, nil, "idle", true)
	if !got.images || !got.pdfs {
		t.Fatalf("support = %+v, want the override for an unknown model", got)
	}
}

func TestDetectionNeedsNoRequestCounterLeak(t *testing.T) {
	var n atomic.Int32
	r := newModelCapRig(t, KindOllama, func(w http.ResponseWriter, req *http.Request) {
		n.Add(1)
		_, _ = w.Write([]byte(`{"capabilities":["vision"]}`))
	})
	r.api.RefreshModelCapabilities(context.Background(), r.row, nil, []string{"a", "b"})
	if n.Load() != 2 {
		t.Fatalf("refresh made %d calls for 2 models", n.Load())
	}
	// Anthropic's refresh is static: no call.
	a := newModelCapRig(t, KindAnthropicAPIKey, func(http.ResponseWriter, *http.Request) {})
	views := a.api.RefreshModelCapabilities(context.Background(), a.row, nil, []string{"x"})
	if a.total() != 0 || views[0].Source != "static" || views[0].Images != "yes" {
		t.Fatalf("anthropic refresh: calls %d views %+v", a.total(), views)
	}
}

func decodeJSON(req *http.Request, v any) error {
	return json.NewDecoder(req.Body).Decode(v)
}

// capsAttachmentRig is an attachment rig whose provider is an
// openai_compatible one (its kind fixes nothing) with the given
// inline_attachments override, and a capability store holding stored.
func capsAttachmentRig(t *testing.T, host *fileHost, override bool, stored *ModelCaps) *convAPIRig {
	t.Helper()
	rig := attachmentRig(t, nil, attachmentPolicyFor(t, "127.0.0.1/32", host))
	api := NewProviderAPI(nil, nil, nil)
	api.caps = &memCaps{}
	// Nothing can be reached for detection: a model nothing is stored for
	// stays unknown.
	api.client = &http.Client{Transport: roundTripFail{}}
	rig.api.caps, rig.api.runner.caps = api, api
	orig := rig.api.plan
	rig.api.plan = func(ctx context.Context, org pgtype.UUID, c LabConfig) (labPlan, error) {
		p, err := orig(ctx, org, c)
		p.provider.Kind = string(KindOpenAICompatible)
		p.provider.InlineAttachments = override
		if stored != nil {
			_ = api.caps.UpsertModelCapability(ctx, sqlc.UpsertModelCapabilityParams{ProviderID: p.provider.ID, Model: p.cfg.Model, Images: string(stored.Images), Pdfs: string(stored.PDFs), Source: capSourceDetected})
		}
		return p, err
	}
	return rig
}

type roundTripFail struct{}

func (roundTripFail) RoundTrip(*http.Request) (*http.Response, error) {
	return nil, context.DeadlineExceeded
}

// TestAttachmentGatingFollowsTheModel: through a create and a follow-up, an
// unattended session (which refuses a file) takes an image only where its
// model takes one: a stored no wins over a true override, a stored yes over
// a false one, and an unknown follows the override.
func TestAttachmentGatingFollowsTheModel(t *testing.T) {
	t.Parallel()
	host := newFileHost(t, false, map[string][]byte{"/a.png": testPNG}, nil)
	for _, tc := range []struct {
		name     string
		override bool
		stored   *ModelCaps
		want     int
	}{
		{"stored no beats a true override", true, &ModelCaps{CapNo, CapNo}, http.StatusUnprocessableEntity},
		{"stored yes beats a false override", false, &ModelCaps{CapYes, CapYes}, http.StatusCreated},
		{"unknown follows a true override", true, nil, http.StatusCreated},
		{"unknown follows a false override", false, nil, http.StatusUnprocessableEntity},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rig := capsAttachmentRig(t, host, tc.override, tc.stored)
			rec := rig.createAttached(t, true, []map[string]string{{"url": host.srv.URL + "/a.png"}})
			if rec.Code != tc.want {
				t.Fatalf("unattended create with an image = %d %s, want %d", rec.Code, rec.Body, tc.want)
			}
		})
	}
	t.Run("follow-up", func(t *testing.T) {
		rig := capsAttachmentRig(t, host, true, &ModelCaps{CapNo, CapNo})
		rig.launcher.mu.Lock()
		rig.launcher.caps.Unattended = true
		rig.launcher.mu.Unlock()
		id := createdID(t, rig.createAttached(t, true, []map[string]string{}))
		rig.waitTurns(t, id, 1)
		rec := rig.sendWith(t, id, "look", attachmentsBody(host.srv.URL+"/a.png"))
		if rec.Code != http.StatusUnprocessableEntity {
			t.Fatalf("unattended follow-up with an image on a no model = %d %s, want 422", rec.Code, rec.Body)
		}
	})
}

func providerErrorMsg(msg string) *harnessv1.FromHarness {
	return &harnessv1.FromHarness{Msg: &harnessv1.FromHarness_AgentEvent{AgentEvent: &harnessv1.AgentEvent{
		Kind: &harnessv1.AgentEvent_ProviderError{ProviderError: &harnessv1.ProviderError{Kind: "server_error", StatusCode: 500, Message: msg}},
	}}}
}

// TestCapabilityErrorMarksTheModel (IMM-2719): a provider error whose body
// says the model takes no images records that for the run's (provider,
// model); a plain 500, another event and a runner with no store record
// nothing.
func TestCapabilityErrorMarksTheModel(t *testing.T) {
	t.Parallel()
	id, _ := newUUID()
	for _, c := range []struct {
		body string
		want bool
	}{
		{"API Error: 500 image input is not supported - hint: you may need to provide the mmproj", true},
		{"Image Input Is Not Supported", true},
		{"this model does not support images", true},
		{"image_url is only supported by certain models", true},
		{"API Error: 500 internal error", false},
		{"", false},
	} {
		st := &memCaps{}
		api := NewProviderAPI(nil, nil, nil)
		api.caps = st
		r := &sessionRunner{caps: api, log: zap.NewNop()}
		r.noteCapabilityError(id, "qwen", providerErrorMsg(c.body))
		got := false
		for i := 0; i < 100 && !got; i++ {
			st.mu.Lock()
			row, ok := st.rows[capKey(id, "qwen")]
			st.mu.Unlock()
			got = ok && row.Images == "no" && row.Source == capSourceError
			if c.want && !got {
				time.Sleep(20 * time.Millisecond)
			} else if !c.want {
				time.Sleep(2 * time.Millisecond)
			}
		}
		if got != c.want {
			t.Errorf("body %q: marked = %v, want %v", c.body, got, c.want)
		}
	}
	// Not a provider error, and no store: nothing, and no panic.
	st := &memCaps{}
	api := NewProviderAPI(nil, nil, nil)
	api.caps = st
	(&sessionRunner{caps: api, log: zap.NewNop()}).noteCapabilityError(id, "m", &harnessv1.FromHarness{})
	(&sessionRunner{log: zap.NewNop()}).noteCapabilityError(id, "m", providerErrorMsg("image input is not supported"))
	time.Sleep(50 * time.Millisecond)
	if len(st.rows) != 0 {
		t.Fatalf("rows = %d, want none", len(st.rows))
	}
}

// capErrorOutcome runs one session through the real record() path: its
// first message carries an image (or not), the harness answers with a
// ProviderError of status 500 and msg, and it reports whether (provider,
// model) ended up marked as taking no images. A positive is polled for; a
// negative asserts that nothing happens, so it waits a fixed settle window
// after the turn completed.
func capErrorOutcome(t *testing.T, image bool, msg string, want bool) {
	t.Helper()
	host := newFileHost(t, false, map[string][]byte{"/a.png": testPNG}, nil)
	rig := capsAttachmentRig(t, host, false, nil)
	store := rig.api.caps.caps.(*memCaps)
	plan := rig.plan
	rig.launcher.mu.Lock()
	rig.launcher.onPrompt = func(s *fakeLabSession, promptID string) {
		s.send(
			agentEvent("main", plan.next(), &harnessv1.TurnStarted{TurnId: "turn-1", PromptId: promptID}),
			agentEvent("main", plan.next(), &harnessv1.ProviderError{Kind: "server_error", StatusCode: 500, Message: msg}),
			agentEvent("main", plan.next(), &harnessv1.TurnCompleted{TurnId: "turn-1", PromptId: promptID, Success: false}),
		)
	}
	rig.launcher.mu.Unlock()
	atts := []map[string]string{}
	if image {
		atts = append(atts, map[string]string{"url": host.srv.URL + "/a.png"})
	}
	rec := rig.createWith(t, "look", atts)
	if rec.Code != http.StatusCreated {
		t.Fatalf("create = %d %s", rec.Code, rec.Body)
	}
	marked := func() bool {
		store.mu.Lock()
		defer store.mu.Unlock()
		for _, r := range store.rows {
			if r.Images == "no" && r.Source == capSourceError {
				return true
			}
		}
		return false
	}
	if want {
		for i := 0; i < 150 && !marked(); i++ {
			time.Sleep(20 * time.Millisecond)
		}
	} else {
		rig.waitTurns(t, createdID(t, rec), 1)
		time.Sleep(300 * time.Millisecond)
	}
	if got := marked(); got != want {
		t.Fatalf("image=%v msg=%q: marked = %v, want %v", image, msg, got, want)
	}
}

// TestCapabilityErrorOnAnImageTurnMarksTheModelThroughRecord (IMM-2719): the
// hook sits in sessionRun.record, so this goes through a real session.
func TestCapabilityErrorOnAnImageTurnMarksTheModelThroughRecord(t *testing.T) {
	t.Parallel()
	t.Run("image turn, capability error", func(t *testing.T) {
		capErrorOutcome(t, true, "image input is not supported", true)
	})
	t.Run("image turn, plain 500", func(t *testing.T) {
		capErrorOutcome(t, true, "upstream exploded", false)
	})
	t.Run("text-only turn, capability error", func(t *testing.T) {
		capErrorOutcome(t, false, "image input is not supported", false)
	})
}
