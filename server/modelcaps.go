package server

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"go.uber.org/zap"

	"github.com/andrewmyhre/huddle/db/sqlc"
)

// What a model takes as input (IMM-2718). It replaces the per-provider
// "Inline image and PDF attachments" checkbox: Huddle asks the provider
// what each model takes, keeps the answer per (provider, model), and sends
// an image or a PDF to the model as a content block only where the answer
// is yes. providers.inline_attachments stays as the override for a model
// whose answer is unknown, and nowhere else.

// CapState is one input type's answer for one model.
type CapState string

const (
	CapYes     CapState = "yes"
	CapNo      CapState = "no"
	CapUnknown CapState = "unknown"
)

// Where a stored answer came from.
const (
	capSourceDetected = "detected"
	capSourceError    = "error"
)

// ModelCaps is what one model takes: images and PDFs as content blocks.
type ModelCaps struct {
	Images CapState
	PDFs   CapState
}

var unknownCaps = ModelCaps{Images: CapUnknown, PDFs: CapUnknown}

func (c ModelCaps) known() bool { return c.Images != CapUnknown || c.PDFs != CapUnknown }

// ModelCapability is one model's capabilities as the API shows them.
type ModelCapability struct {
	Model      string     `json:"model" doc:"The model id."`
	Images     string     `json:"images" enum:"yes,no,unknown" doc:"Whether the model takes images as content blocks. unknown means Huddle could not tell: the provider does not say, or (llama-swap) the model is not running, and detecting it would load it. While unknown, the provider's inline_attachments override decides."`
	PDFs       string     `json:"pdfs" enum:"yes,no,unknown" doc:"Whether the model takes PDFs as content blocks."`
	Source     string     `json:"source" enum:"detected,error,static,none" doc:"detected: the provider's own report. error: a capability error on a turn marked the model as taking no images. static: fixed by the provider's kind. none: nothing is known yet."`
	DetectedAt *time.Time `json:"detected_at,omitempty" required:"false" nullable:"false" doc:"When the answer was stored; left out for a static or missing one."`
}

// capStore is the storage of detected capabilities; *sqlc.Queries is one.
type capStore interface {
	GetModelCapability(ctx context.Context, arg sqlc.GetModelCapabilityParams) (sqlc.ProviderModelCapability, error)
	ListModelCapabilitiesOfOrganization(ctx context.Context, organizationID pgtype.UUID) ([]sqlc.ProviderModelCapability, error)
	ListModelCapabilitiesOfProvider(ctx context.Context, providerID pgtype.UUID) ([]sqlc.ProviderModelCapability, error)
	UpsertModelCapability(ctx context.Context, arg sqlc.UpsertModelCapabilityParams) error
	DeleteModelCapabilitiesOfProvider(ctx context.Context, providerID pgtype.UUID) error
	DeleteModelCapability(ctx context.Context, arg sqlc.DeleteModelCapabilityParams) error
}

// capDetectTimeout bounds one batch of probes.
const capDetectTimeout = 8 * time.Second

// capDetectMaxModels bounds how many models one refresh probes.
const capDetectMaxModels = 100

// staticCaps is the answer fixed by a provider's kind, and whether the
// kind fixes one: Anthropic's current models take images and PDFs as
// content blocks, DeepSeek's take text only.
func staticCaps(kind ProviderKind) (ModelCaps, bool) {
	switch kind {
	case KindAnthropicAPIKey:
		return ModelCaps{Images: CapYes, PDFs: CapYes}, true
	case KindDeepSeek:
		return ModelCaps{Images: CapNo, PDFs: CapNo}, true
	}
	return ModelCaps{}, false
}

func capStateOf(b *bool) CapState {
	switch {
	case b == nil:
		return CapUnknown
	case *b:
		return CapYes
	}
	return CapNo
}

// capRoot is base with a trailing /v1 and slashes removed: the server's
// root, where /model/info, /api/show, /running and /props live.
func capRoot(base string) string {
	b := strings.TrimRight(base, "/")
	return strings.TrimSuffix(b, "/v1")
}

// capProbe is one batch of detections against one provider. It fetches
// what several models share (LiteLLM's model list, llama-swap's running
// list) once.
type capProbe struct {
	p      *ProviderAPI
	row    sqlc.Provider
	secret []byte
	root   string

	litellm    map[string]ModelCaps
	litellmErr bool
	running    map[string]bool
	swap       bool
	swapDone   bool
}

func (p *ProviderAPI) newProbe(row sqlc.Provider, secret []byte) *capProbe {
	return &capProbe{p: p, row: row, secret: secret, root: capRoot(row.BaseUrl)}
}

// do sends one request, returning the body of a 200 and whether it was.
func (c *capProbe) do(ctx context.Context, method, endpoint string, body []byte) ([]byte, bool) {
	var rd io.Reader
	if body != nil {
		rd = bytes.NewReader(body)
	}
	req, err := http.NewRequestWithContext(ctx, method, endpoint, rd)
	if err != nil {
		return nil, false
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if len(c.secret) > 0 {
		req.Header.Set("Authorization", "Bearer "+string(c.secret))
	}
	resp, err := c.p.clientFor(c.row.OrganizationID).Do(req)
	if err != nil {
		return nil, false
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		return nil, false
	}
	b, err := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
	if err != nil {
		return nil, false
	}
	return b, true
}

// detect is what the provider says model takes. Every failure is unknown,
// never an error: a provider that cannot say is not a failed save.
func (c *capProbe) detect(ctx context.Context, model string) ModelCaps {
	switch ProviderKind(c.row.Kind) {
	case KindAnthropicAPIKey, KindDeepSeek:
		s, _ := staticCaps(ProviderKind(c.row.Kind))
		return s
	case KindLiteLLM:
		return c.detectLiteLLM(ctx, model)
	case KindOllama:
		return c.detectOllama(ctx, model)
	case KindOpenAICompatible:
		return c.detectLlama(ctx, model)
	}
	return unknownCaps
}

// detectLiteLLM reads GET /model/info: per model, model_info.supports_vision
// and supports_pdf_input. A model listed under several deployments is yes
// when any takes it. A field that is absent or null is unknown.
func (c *capProbe) detectLiteLLM(ctx context.Context, model string) ModelCaps {
	if c.litellm == nil && !c.litellmErr {
		body, ok := c.do(ctx, http.MethodGet, c.root+"/model/info", nil)
		var doc struct {
			Data []struct {
				ModelName string `json:"model_name"`
				ModelInfo struct {
					Vision *bool `json:"supports_vision"`
					PDF    *bool `json:"supports_pdf_input"`
				} `json:"model_info"`
			} `json:"data"`
		}
		if !ok || json.Unmarshal(body, &doc) != nil {
			c.litellmErr = true
		} else {
			c.litellm = map[string]ModelCaps{}
			for _, d := range doc.Data {
				cur, seen := c.litellm[d.ModelName]
				if !seen {
					cur = unknownCaps
				}
				cur.Images = mergeCap(cur.Images, capStateOf(d.ModelInfo.Vision))
				cur.PDFs = mergeCap(cur.PDFs, capStateOf(d.ModelInfo.PDF))
				c.litellm[d.ModelName] = cur
			}
		}
	}
	if c.litellm == nil {
		return unknownCaps
	}
	if caps, ok := c.litellm[model]; ok {
		return caps
	}
	return unknownCaps
}

// mergeCap combines two deployments' answers: yes beats no beats unknown.
func mergeCap(a, b CapState) CapState {
	if a == CapYes || b == CapYes {
		return CapYes
	}
	if a == CapNo || b == CapNo {
		return CapNo
	}
	return CapUnknown
}

// detectOllama reads POST /api/show: capabilities includes "vision" for a
// model that takes images. A reply without a capabilities list (an older
// Ollama) is unknown. Ollama takes no PDF as a document block.
func (c *capProbe) detectOllama(ctx context.Context, model string) ModelCaps {
	req, _ := json.Marshal(map[string]string{"model": model})
	body, ok := c.do(ctx, http.MethodPost, c.root+"/api/show", req)
	if !ok {
		return unknownCaps
	}
	var doc struct {
		Capabilities []string `json:"capabilities"`
	}
	if json.Unmarshal(body, &doc) != nil || doc.Capabilities == nil {
		return unknownCaps
	}
	for _, cap := range doc.Capabilities {
		if cap == "vision" {
			return ModelCaps{Images: CapYes, PDFs: CapNo}
		}
	}
	return ModelCaps{Images: CapNo, PDFs: CapNo}
}

// detectLlama reads a llama.cpp server's /props modalities.vision. Behind
// llama-swap that is /upstream/<model>/props, and asking it for a model
// that is not loaded would load it and swap the GPU, so it is asked only for
// a model /running lists as ready; any other is unknown, to be learned when
// the model is first used. With no /running (a plain llama-server) it reads
// /props. Neither answering is unknown. llama.cpp takes no PDF block.
func (c *capProbe) detectLlama(ctx context.Context, model string) ModelCaps {
	if !c.swapDone {
		c.swapDone = true
		if body, ok := c.do(ctx, http.MethodGet, c.root+"/running", nil); ok {
			var doc struct {
				Running []struct {
					Model string `json:"model"`
					State string `json:"state"`
				} `json:"running"`
			}
			if json.Unmarshal(body, &doc) == nil && doc.Running != nil {
				c.swap = true
				c.running = map[string]bool{}
				for _, r := range doc.Running {
					if r.State == "" || r.State == "ready" {
						c.running[r.Model] = true
					}
				}
			}
		}
	}
	endpoint := c.root + "/props"
	if c.swap {
		if !c.running[model] {
			return unknownCaps
		}
		endpoint = c.root + "/upstream/" + url.PathEscape(model) + "/props"
	}
	body, ok := c.do(ctx, http.MethodGet, endpoint, nil)
	if !ok {
		return unknownCaps
	}
	var doc struct {
		Modalities *struct {
			Vision *bool `json:"vision"`
		} `json:"modalities"`
	}
	if json.Unmarshal(body, &doc) != nil || doc.Modalities == nil || doc.Modalities.Vision == nil {
		return unknownCaps
	}
	if *doc.Modalities.Vision {
		return ModelCaps{Images: CapYes, PDFs: CapNo}
	}
	return ModelCaps{Images: CapNo, PDFs: CapNo}
}

func (p *ProviderAPI) store() capStore {
	if p == nil {
		return nil
	}
	if p.caps != nil {
		return p.caps
	}
	if p.pool != nil {
		return sqlc.New(p.pool)
	}
	return nil
}

func capsFromRow(r sqlc.ProviderModelCapability) ModelCaps {
	return ModelCaps{Images: CapState(r.Images), PDFs: CapState(r.Pdfs)}
}

// ModelCapabilities is what model of provider row takes: fixed by the
// kind, else the stored answer, else (with detect) a probe whose answer is
// stored when it is not unknown. detect false never touches the network.
func (p *ProviderAPI) ModelCapabilities(ctx context.Context, row sqlc.Provider, secret []byte, model string, detect bool) ModelCaps {
	if s, ok := staticCaps(ProviderKind(row.Kind)); ok {
		return s
	}
	st := p.store()
	if st == nil || model == "" {
		return unknownCaps
	}
	got, err := st.GetModelCapability(ctx, sqlc.GetModelCapabilityParams{ProviderID: row.ID, Model: model})
	if err == nil {
		return capsFromRow(got)
	}
	if !errors.Is(err, pgx.ErrNoRows) || !detect {
		return unknownCaps
	}
	dctx, cancel := context.WithTimeout(ctx, capDetectTimeout)
	defer cancel()
	caps := p.newProbe(row, secret).detect(dctx, model)
	if caps.known() {
		p.saveCaps(ctx, row.ID, model, caps, capSourceDetected)
	}
	return caps
}

func (p *ProviderAPI) saveCaps(ctx context.Context, id pgtype.UUID, model string, caps ModelCaps, source string) {
	st := p.store()
	if st == nil {
		return
	}
	err := st.UpsertModelCapability(ctx, sqlc.UpsertModelCapabilityParams{
		ProviderID: id, Model: model, Images: string(caps.Images), Pdfs: string(caps.PDFs), Source: source,
	})
	if err != nil {
		p.log.Warn("cannot store a model's capabilities", zap.String("provider_id", uuidString(id)), zap.Error(err))
	}
}

// MarkModelNoImages records that model of provider id takes no images, as
// learned from a capability error on a turn (IMM-2719). It is the one call
// for that: the next message with an image on that model goes as a file
// instead of a block. Its PDF answer is kept if one is stored, else unknown.
// A save of the provider or a refresh that detects the model drops or
// replaces it.
func (p *ProviderAPI) MarkModelNoImages(ctx context.Context, id pgtype.UUID, model string) error {
	st := p.store()
	if st == nil || model == "" || !id.Valid {
		return errors.New("no capability store")
	}
	pdfs := CapUnknown
	if cur, err := st.GetModelCapability(ctx, sqlc.GetModelCapabilityParams{ProviderID: id, Model: model}); err == nil {
		pdfs = CapState(cur.Pdfs)
	}
	return st.UpsertModelCapability(ctx, sqlc.UpsertModelCapabilityParams{
		ProviderID: id, Model: model, Images: string(CapNo), Pdfs: string(pdfs), Source: capSourceError,
	})
}

// ForgetModelCapabilities drops everything stored for provider id: it is
// being saved, so what it takes is asked again.
func (p *ProviderAPI) ForgetModelCapabilities(ctx context.Context, id pgtype.UUID) {
	if st := p.store(); st != nil {
		if err := st.DeleteModelCapabilitiesOfProvider(ctx, id); err != nil {
			p.log.Warn("cannot drop a provider's model capabilities", zap.String("provider_id", uuidString(id)), zap.Error(err))
		}
	}
}

// RefreshModelCapabilities probes models of provider row (at most
// capDetectMaxModels) and stores each answer that is known, then returns
// every model's capability. An unknown probe keeps a detected answer, so a
// model that is not loaded keeps it, but clears one learned from an error
// (clearLearned), so a false "no" is undone by the next refresh.
func (p *ProviderAPI) RefreshModelCapabilities(ctx context.Context, row sqlc.Provider, secret []byte, models []string) []ModelCapability {
	_, static := staticCaps(ProviderKind(row.Kind))
	if st := p.store(); st != nil && !static {
		dctx, cancel := context.WithTimeout(ctx, capDetectTimeout)
		probe := p.newProbe(row, secret)
		for i, m := range models {
			if i >= capDetectMaxModels || dctx.Err() != nil {
				break
			}
			if caps := probe.detect(dctx, m); caps.known() {
				p.saveCaps(ctx, row.ID, m, caps, capSourceDetected)
			} else {
				p.clearLearned(ctx, st, row.ID, m)
			}
		}
		cancel()
	}
	return p.CapabilitiesOf(ctx, row, models)
}

// clearLearned drops model's stored answer when it was learned from an error
// (source error) and the probe could not say: a "no" learned from one failed
// turn must not outlive a refresh, or a false one could never be undone.
// A detected answer is left, since an unknown probe does not contradict it.
func (p *ProviderAPI) clearLearned(ctx context.Context, st capStore, id pgtype.UUID, model string) {
	cur, err := st.GetModelCapability(ctx, sqlc.GetModelCapabilityParams{ProviderID: id, Model: model})
	if err != nil || cur.Source != capSourceError {
		return
	}
	if err := st.DeleteModelCapability(ctx, sqlc.DeleteModelCapabilityParams{ProviderID: id, Model: model}); err != nil {
		p.log.Warn("cannot clear a learned model capability", zap.String("provider_id", uuidString(id)), zap.Error(err))
	}
}

// CapabilitiesOf is the stored (or static) capability of each of models,
// in order, with no probe.
func (p *ProviderAPI) CapabilitiesOf(ctx context.Context, row sqlc.Provider, models []string) []ModelCapability {
	stored := map[string]sqlc.ProviderModelCapability{}
	if st := p.store(); st != nil {
		if rows, err := st.ListModelCapabilitiesOfProvider(ctx, row.ID); err == nil {
			for _, r := range rows {
				stored[r.Model] = r
			}
		}
	}
	out := make([]ModelCapability, 0, len(models))
	for _, m := range models {
		out = append(out, capabilityView(ProviderKind(row.Kind), m, stored[m], stored[m].Model != ""))
	}
	return out
}

// capabilityView shapes one model's answer for the API.
func capabilityView(kind ProviderKind, model string, r sqlc.ProviderModelCapability, have bool) ModelCapability {
	if s, ok := staticCaps(kind); ok {
		return ModelCapability{Model: model, Images: string(s.Images), PDFs: string(s.PDFs), Source: "static"}
	}
	if !have {
		return ModelCapability{Model: model, Images: string(CapUnknown), PDFs: string(CapUnknown), Source: "none"}
	}
	v := ModelCapability{Model: model, Images: r.Images, PDFs: r.Pdfs, Source: r.Source}
	if r.DetectedAt.Valid {
		t := r.DetectedAt.Time
		v.DetectedAt = &t
	}
	return v
}

// CapabilitiesByProvider is the stored capability of every model of an
// organization's providers that has one, by provider id then model, for a
// project's providers list. It never probes.
func (p *ProviderAPI) CapabilitiesByProvider(ctx context.Context, org pgtype.UUID) map[string]map[string]sqlc.ProviderModelCapability {
	out := map[string]map[string]sqlc.ProviderModelCapability{}
	st := p.store()
	if st == nil {
		return out
	}
	rows, err := st.ListModelCapabilitiesOfOrganization(ctx, org)
	if err != nil {
		p.log.Warn("cannot read model capabilities", zap.Error(err))
		return out
	}
	for _, r := range rows {
		id := uuidString(r.ProviderID)
		if out[id] == nil {
			out[id] = map[string]sqlc.ProviderModelCapability{}
		}
		out[id][r.Model] = r
	}
	return out
}

// inlineSupport is whether a message's images and PDFs go to the model as
// content blocks, resolved for one (provider, model).
type inlineSupport struct{ images, pdfs bool }

// takes reports whether an attachment of media type mt goes inline.
func (s inlineSupport) takes(mt string) bool {
	if mt == "application/pdf" {
		return s.pdfs
	}
	return s.images
}

// InlineSupport resolves what a (provider, model) takes: a yes sends blocks,
// a no never does (whatever the override says), and an unknown follows the
// provider's inline_attachments override. detect false reads the stored
// answer only.
func (p *ProviderAPI) InlineSupport(ctx context.Context, row sqlc.Provider, secret []byte, model string, detect bool) inlineSupport {
	caps := p.ModelCapabilities(ctx, row, secret, model, detect)
	return inlineFrom(caps, row.InlineAttachments)
}

func inlineFrom(caps ModelCaps, override bool) inlineSupport {
	pick := func(s CapState) bool {
		switch s {
		case CapYes:
			return true
		case CapNo:
			return false
		}
		return override
	}
	return inlineSupport{images: pick(caps.Images), pdfs: pick(caps.PDFs)}
}

// imageCapabilityPatterns are the known spellings of "this model cannot take
// an image", matched on the error's body and never its status (llama.cpp
// answers 500). It mirrors ui/src/lib/providerError.ts (IMM-2719); keep the
// two tables the same.
var imageCapabilityPatterns = []*regexp.Regexp{
	regexp.MustCompile(`(?i)image input is not supported`),
	regexp.MustCompile(`(?i)provide the mmproj`),
	regexp.MustCompile(`(?i)does not support image`),
	regexp.MustCompile(`(?i)image_url is only supported by certain models`),
}

// isImageCapabilityText reports whether a provider error's text says the
// model cannot take an image.
func isImageCapabilityText(s string) bool {
	for _, p := range imageCapabilityPatterns {
		if p.MatchString(s) {
			return true
		}
	}
	return false
}
