package server

import (
	"context"
	"encoding/json"
	"errors"
	"github.com/jackc/pgx/v5/pgtype"
	"math"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/danielgtaylor/huma/v2"

	"github.com/andrewmyhre/huddle/db/sqlc"
	harnessv1 "github.com/andrewmyhre/huddle/harness/gen/harnessv1"
)

// temperatureCaps is the Hello of a harness that honours temperatures and
// runs unattended sessions.
func temperatureCaps() *harnessv1.Capabilities {
	return &harnessv1.Capabilities{Temperature: true, Unattended: true, StructuredOutput: true}
}

func tp(t float64) *float64 { return &t }

// asOllama makes the rig's provider an Ollama one from here on, for a
// temperature to be in range: the rig's own provider is anthropic_api_key,
// whose Claude models take none.
func (rig *convAPIRig) asOllama() {
	inner := rig.api.plan
	rig.api.plan = func(ctx context.Context, org pgtype.UUID, c LabConfig) (labPlan, error) {
		p, err := inner(ctx, org, c)
		p.provider.Kind = string(KindOllama)
		return p, err
	}
}

// TestCheckTemperature: each provider kind's range, both ends included,
// the kinds and harnesses that cannot take one, and the refusal's shape: a
// 422 naming body.temperature (IMM-2219).
func TestCheckTemperature(t *testing.T) {
	t.Parallel()
	plan := func(harness string, kind ProviderKind) labPlan {
		return labPlan{cfg: LabConfig{Harness: harness}, provider: sqlc.Provider{Kind: string(kind)}}
	}
	for _, c := range []struct {
		harness string
		kind    ProviderKind
		t       *float64
		ok      bool
	}{
		{LabHarnessClaude, KindAnthropicAPIKey, nil, true},
		{LabHarnessClaude, KindAnthropicAPIKey, tp(0), false},
		{LabHarnessClaude, KindAnthropicAPIKey, tp(0.5), false},
		{LabHarnessClaude, KindAnthropicAPIKey, tp(1), false},
		{LabHarnessClaude, KindOllama, tp(0), true},
		{LabHarnessClaude, KindOllama, tp(-0.01), false},
		{LabHarnessClaude, KindOllama, tp(math.NaN()), false},
		{LabHarnessClaude, KindOllama, tp(2), true},
		{LabHarnessClaude, KindOllama, tp(2.01), false},
		{LabHarnessClaude, KindOpenAICompatible, tp(1.5), true},
		{LabHarnessClaude, KindOpenAICompatible, tp(2.01), false},
		{LabHarnessClaude, KindLiteLLM, tp(0.5), false},
		{LabHarnessClaude, KindDeepSeek, tp(0.5), false},
		{"some-other-harness", KindOllama, tp(0.5), false},
		{"some-other-harness", KindOllama, nil, true},
	} {
		err := checkTemperature(plan(c.harness, c.kind), c.t)
		name := c.harness + "/" + string(c.kind)
		if c.ok {
			if err != nil {
				t.Errorf("%s %v: %v, want accepted", name, c.t, err)
			}
			continue
		}
		var em *huma.ErrorModel
		if !errors.As(err, &em) || em.Status != http.StatusUnprocessableEntity || len(em.Errors) != 1 || em.Errors[0].Location != "body.temperature" {
			t.Errorf("%s %v: err = %v, want a 422 naming body.temperature", name, *c.t, err)
			continue
		}
		// An Anthropic provider is refused for its models, whatever the
		// value, and says so.
		if c.kind == KindAnthropicAPIKey && c.harness == LabHarnessClaude && em.Errors[0].Message != anthropicNoTemperature {
			t.Errorf("%s %v: message %q, want %q", name, *c.t, em.Errors[0].Message, anthropicNoTemperature)
		}
	}
}

// TestAcceptsTemperature: the one rule behind both checkTemperature and the
// providers list's accepts_temperature, per kind and harness, and that the
// check agrees with it for an in-range value (IMM-2403).
func TestAcceptsTemperature(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		harness string
		kind    ProviderKind
		want    bool
	}{
		{LabHarnessClaude, KindOllama, true},
		{LabHarnessClaude, KindOpenAICompatible, true},
		{LabHarnessClaude, KindAnthropicAPIKey, false},
		{LabHarnessClaude, KindLiteLLM, false},
		{LabHarnessClaude, KindDeepSeek, false},
		{LabHarnessClaude, ProviderKind("nope"), false},
		{"some-other-harness", KindOllama, false},
	} {
		if got := acceptsTemperature(c.harness, c.kind); got != c.want {
			t.Errorf("acceptsTemperature(%s, %s) = %v, want %v", c.harness, c.kind, got, c.want)
		}
		p := labPlan{cfg: LabConfig{Harness: c.harness}, provider: sqlc.Provider{Kind: string(c.kind)}}
		if err := checkTemperature(p, tp(1)); (err == nil) != c.want {
			t.Errorf("checkTemperature(%s, %s) = %v, disagrees with acceptsTemperature %v", c.harness, c.kind, err, c.want)
		}
	}
}

// postJSON posts body as JSON to path.
func (rig *convAPIRig) postJSON(t *testing.T, path string, body map[string]any) *httptest.ResponseRecorder {
	t.Helper()
	b, err := json.Marshal(body)
	if err != nil {
		t.Fatal(err)
	}
	return rig.do(t, http.MethodPost, path, string(b))
}

// TestSessionTemperatureReachesTheHarness: a create with temperature
// 0 stores it on the first message, answers it, and sends the harness a
// Prompt with temperature 0, set rather than left out; each follow-up
// carries its own, and one without carries none (IMM-2219).
func TestSessionTemperatureReachesTheHarness(t *testing.T) {
	t.Parallel()
	rig := newConvAPIRig(t, nil)
	rig.launcher.caps = temperatureCaps()
	rig.asOllama()
	rec := rig.postJSON(t, convPath(ConversationsPath, rig.project, ""), map[string]any{
		"provider_id": rig.provider, "model": "claude-test", "message": "score it", "temperature": 0,
	})
	if rec.Code != http.StatusCreated {
		t.Fatalf("create = %d: %s", rec.Code, rec.Body)
	}
	var created ConversationCreatedOutput
	if err := json.Unmarshal(rec.Body.Bytes(), &created.Body); err != nil {
		t.Fatal(err)
	}
	id := created.Body.Conversation.ID
	if m := created.Body.Message; m.Temperature == nil || *m.Temperature != 0 {
		t.Errorf("first message temperature = %v, want 0", m.Temperature)
	}
	rig.waitTurns(t, id, 1)
	msgs := convPath(ConversationMessagesPath, rig.project, id)
	if rec := rig.postJSON(t, msgs, map[string]any{"message": "again", "temperature": 0.5}); rec.Code != http.StatusAccepted {
		t.Fatalf("follow-up = %d: %s", rec.Code, rec.Body)
	}
	rig.waitTurns(t, id, 2)
	if rec := rig.send(t, id, "default"); rec.Code != http.StatusAccepted {
		t.Fatalf("plain follow-up = %d: %s", rec.Code, rec.Body)
	}
	out := rig.waitTurns(t, id, 3)
	s := rig.launcher.all()[0]
	s.mu.Lock()
	sent := append([]*float64(nil), s.temperatures...)
	s.mu.Unlock()
	want := []*float64{tp(0), tp(0.5), nil}
	if len(sent) != len(want) {
		t.Fatalf("harness was sent %d prompts, want %d", len(sent), len(want))
	}
	for i := range want {
		if !sameTemperature(sent[i], want[i]) {
			t.Errorf("prompt %d temperature = %v, want %v", i+1, show(sent[i]), show(want[i]))
		}
		if got := out.Body.Messages[i].Temperature; !sameTemperature(got, want[i]) {
			t.Errorf("message %d temperature = %v, want %v", i+1, show(got), show(want[i]))
		}
	}
	// Once it has ended, the messages are read back from their rows.
	if rec := rig.do(t, http.MethodPost, convPath(ConversationStopPath, rig.project, id), ""); rec.Code != http.StatusOK {
		t.Fatalf("stop = %d: %s", rec.Code, rec.Body)
	}
	waitUntil(t, "the session to end", func() bool { return rig.api.runner.activeSession(id) == nil })
	ended := rig.get(t, id).Body.Messages
	if len(ended) != len(want) {
		t.Fatalf("%d messages after the stop, want %d", len(ended), len(want))
	}
	for i := range want {
		if !sameTemperature(ended[i].Temperature, want[i]) {
			t.Errorf("stored message %d answered temperature %v, want %v", i+1, show(ended[i].Temperature), show(want[i]))
		}
	}
	var stored []sqlc.SessionMessage
	waitUntil(t, "three messages stored", func() bool {
		rig.db.mu.Lock()
		defer rig.db.mu.Unlock()
		stored = append([]sqlc.SessionMessage(nil), rig.db.messages[mustUUID(t, id)]...)
		return len(stored) == 3
	})
	for i := range want {
		var got *float64
		if stored[i].Temperature.Valid {
			got = &stored[i].Temperature.Float64
		}
		if !sameTemperature(got, want[i]) {
			t.Errorf("stored message %d temperature = %v, want %v", i+1, show(got), show(want[i]))
		}
	}
}

// TestSessionTemperatureRefused: on an Anthropic provider any
// temperature is a 422 naming body.temperature, on a create and on a
// follow-up, and nothing is launched or sent; out of the API's widest
// range it is refused on any provider; on an Ollama provider a value in
// its range is accepted (IMM-2219).
func TestSessionTemperatureRefused(t *testing.T) {
	t.Parallel()
	rig := newConvAPIRig(t, nil)
	rig.launcher.caps = temperatureCaps()
	create := convPath(ConversationsPath, rig.project, "")
	for _, v := range []float64{0, 0.5, 2.5, -1} {
		rec := rig.postJSON(t, create, map[string]any{"provider_id": rig.provider, "model": "claude-test", "message": "m", "temperature": v})
		if rec.Code != http.StatusUnprocessableEntity || !strings.Contains(rec.Body.String(), "body.temperature") {
			t.Errorf("anthropic create at %v = %d: %s, want 422 naming body.temperature", v, rec.Code, rec.Body)
		}
		if v >= 0 && v <= 2 && !strings.Contains(rec.Body.String(), "do not take a temperature") {
			t.Errorf("anthropic create at %v: %s, want it to say the models take no temperature", v, rec.Body)
		}
	}
	if n := len(rig.launcher.all()); n != 0 {
		t.Fatalf("%d harnesses launched for refused creates", n)
	}
	c := rig.create(t, "hello")
	rig.waitTurns(t, c.ID, 1)
	rec := rig.postJSON(t, convPath(ConversationMessagesPath, rig.project, c.ID), map[string]any{"message": "m", "temperature": 0})
	if rec.Code != http.StatusUnprocessableEntity || !strings.Contains(rec.Body.String(), "do not take a temperature") {
		t.Errorf("anthropic follow-up at 0 = %d: %s, want 422 saying the models take no temperature", rec.Code, rec.Body)
	}
	if n := len(rig.launcher.all()[0].promptList()); n != 1 {
		t.Errorf("harness was sent %d prompts, want only the first", n)
	}

	rig.asOllama()
	for _, v := range []float64{2.5, -1} {
		rec := rig.postJSON(t, create, map[string]any{"provider_id": rig.provider, "model": "claude-test", "message": "m", "temperature": v})
		if rec.Code != http.StatusUnprocessableEntity || !strings.Contains(rec.Body.String(), "body.temperature") {
			t.Errorf("ollama create at %v = %d: %s, want 422 naming body.temperature", v, rec.Code, rec.Body)
		}
	}
	if rec := rig.postJSON(t, create, map[string]any{"provider_id": rig.provider, "model": "claude-test", "message": "m", "temperature": 1.5}); rec.Code != http.StatusCreated {
		t.Errorf("ollama create at 1.5 = %d: %s, want 201", rec.Code, rec.Body)
	}
	if rec := rig.postJSON(t, convPath(ConversationMessagesPath, rig.project, c.ID), map[string]any{"message": "m", "temperature": 1.5}); rec.Code != http.StatusAccepted {
		t.Errorf("ollama follow-up at 1.5 = %d: %s, want 202", rec.Code, rec.Body)
	}
}

// TestSessionTemperatureNeedsTheCapability: a message with a
// temperature, due on a harness whose Hello did not advertise one, is
// never sent: the session stops failed, saying why, rather than run
// the turn at the default (IMM-2219).
func TestSessionTemperatureNeedsTheCapability(t *testing.T) {
	t.Parallel()
	rig := newConvAPIRig(t, nil)
	rig.launcher.caps = &harnessv1.Capabilities{StructuredOutput: true}
	rig.asOllama()
	rec := rig.postJSON(t, convPath(ConversationsPath, rig.project, ""), map[string]any{
		"provider_id": rig.provider, "model": "claude-test", "message": "m", "temperature": 0,
	})
	if rec.Code != http.StatusCreated {
		t.Fatalf("create = %d: %s", rec.Code, rec.Body)
	}
	var created ConversationCreatedOutput
	if err := json.Unmarshal(rec.Body.Bytes(), &created.Body); err != nil {
		t.Fatal(err)
	}
	id := created.Body.Conversation.ID
	var out ConversationOutput
	waitUntil(t, "the session to end", func() bool {
		out = rig.get(t, id)
		s := out.Body.Conversation.Status
		return s != SessionRunning
	})
	if s := out.Body.Conversation.Status; s != SessionFailed {
		t.Errorf("status = %s, want failed", s)
	}
	if n := len(rig.launcher.all()[0].promptList()); n != 0 {
		t.Errorf("harness was sent %d prompts, want none", n)
	}
	if !strings.Contains(rig.db.everything()+rig.logs.String(), "did not advertise temperature") {
		t.Error("the reason was neither stored nor logged")
	}
}

// TestSessionTemperatureUnattendedSingleReply: a temperature works
// with an unattended, single-reply session: the prompt carries it and
// the session stops after its reply (IMM-2219 with IMM-2217 and
// IMM-2222).
func TestSessionTemperatureUnattendedSingleReply(t *testing.T) {
	t.Parallel()
	rig := newConvAPIRig(t, nil)
	rig.launcher.caps = temperatureCaps()
	rig.asOllama()
	rec := rig.postJSON(t, convPath(ConversationsPath, rig.project, ""), map[string]any{
		"provider_id": rig.provider, "model": "claude-test", "message": "untrusted", "temperature": 0,
		"unattended": true, "single_reply": true,
	})
	if rec.Code != http.StatusCreated {
		t.Fatalf("create = %d: %s", rec.Code, rec.Body)
	}
	var created ConversationCreatedOutput
	if err := json.Unmarshal(rec.Body.Bytes(), &created.Body); err != nil {
		t.Fatal(err)
	}
	id := created.Body.Conversation.ID
	var out ConversationOutput
	waitUntil(t, "the session to stop", func() bool {
		out = rig.get(t, id)
		return out.Body.Conversation.Status != SessionRunning
	})
	if s := out.Body.Conversation.Status; s != SessionStopped {
		t.Errorf("status = %s, want stopped", s)
	}
	s := rig.launcher.all()[0]
	s.mu.Lock()
	sent := append([]*float64(nil), s.temperatures...)
	s.mu.Unlock()
	if len(sent) != 1 || !sameTemperature(sent[0], tp(0)) {
		t.Errorf("harness temperatures = %v, want [0]", sent)
	}
	if _, ok := s.spec.Env[UnattendedEnv]; !ok {
		t.Error("the harness was not launched unattended")
	}
}

func sameTemperature(a, b *float64) bool {
	return (a == nil) == (b == nil) && (a == nil || *a == *b)
}

func show(t *float64) any {
	if t == nil {
		return "none"
	}
	return *t
}

// TestSessionTemperatureOnResume: a message with a temperature to a
// session that ended idle relaunches the harness and sends that
// message with its temperature (IMM-2219).
func TestSessionTemperatureOnResume(t *testing.T) {
	t.Parallel()
	rig := newConvAPIRig(t, nil)
	rig.launcher.caps = temperatureCaps()
	rig.asOllama()
	c := rig.create(t, "hello")
	rig.waitTurns(t, c.ID, 1)
	rig.endIdle(t, c.ID, 0)
	rec := rig.postJSON(t, convPath(ConversationMessagesPath, rig.project, c.ID), map[string]any{"message": "cold", "temperature": 0.25})
	if rec.Code != http.StatusAccepted {
		t.Fatalf("resume = %d: %s", rec.Code, rec.Body)
	}
	var sent SendConversationMessageOutput
	if err := json.Unmarshal(rec.Body.Bytes(), &sent.Body); err != nil {
		t.Fatal(err)
	}
	if !sameTemperature(sent.Body.Message.Temperature, tp(0.25)) {
		t.Errorf("answered temperature = %v, want 0.25", show(sent.Body.Message.Temperature))
	}
	rig.waitTurns(t, c.ID, 2)
	sessions := rig.launcher.all()
	if len(sessions) != 2 {
		t.Fatalf("launched %d harnesses, want 2", len(sessions))
	}
	s := sessions[1]
	s.mu.Lock()
	got := append([]*float64(nil), s.temperatures...)
	s.mu.Unlock()
	if len(got) != 1 || !sameTemperature(got[0], tp(0.25)) {
		t.Errorf("resumed harness temperatures = %v, want [0.25]", got)
	}
}

// TestSessionTemperatureQueuedOnAutoResume: a message left queued
// with a temperature by a launch that ended keeps it when the auto-resume
// (IMM-2209, resumeQueued) rebuilds the queue from the stored row, so the
// resumed harness is sent it, and a queued message stored with none is
// sent with none (IMM-2219).
func TestSessionTemperatureQueuedOnAutoResume(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		stored pgtype.Float8
		want   *float64
	}{
		{"with a temperature", pgtype.Float8{Float64: 0.25, Valid: true}, tp(0.25)},
		{"without one", pgtype.Float8{}, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rig := newConvAPIRig(t, nil)
			rig.launcher.caps = temperatureCaps()
			rig.asOllama()
			cid, id := rig.queueOn(t, "left queued")
			rig.db.mu.Lock()
			rig.db.messages[id][1].Temperature = tc.stored
			rig.db.mu.Unlock()
			if got := rig.api.resumeQueued(cid); got != resumeSettled {
				t.Fatalf("outcome = %v, want settled", got)
			}
			rig.waitTurns(t, cid, 2)
			sessions := rig.launcher.all()
			if len(sessions) != 2 {
				t.Fatalf("launched %d harnesses, want 2", len(sessions))
			}
			s := sessions[1]
			s.mu.Lock()
			got := append([]*float64(nil), s.temperatures...)
			s.mu.Unlock()
			if len(got) != 1 || !sameTemperature(got[0], tc.want) {
				t.Errorf("resumed harness temperatures = %v, want [%v]", got, show(tc.want))
			}
		})
	}
}
