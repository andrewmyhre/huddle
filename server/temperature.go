package server

import (
	"context"
	"fmt"
	"math"

	"github.com/danielgtaylor/huma/v2"
	"github.com/jackc/pgx/v5/pgtype"

	sqlc "github.com/andrewmyhre/huddle/db/sqlc"
)

// Temperature on a message (IMM-2219). A message may carry a sampling
// temperature for its turn: it is stored on the message
// (session_messages.temperature, migration 000023), sent to the harness
// as Prompt.temperature, and the harness gives it to the main model calls of
// that turn. Absent means the provider's default, as before. It is a
// per-turn sampling hint only: Huddle still chooses the model.
//
// Nothing is ignored silently. The API refuses, with a 422 naming
// body.temperature, a value outside the provider's range and a harness that
// cannot honour one; and a harness whose Hello does not advertise
// Capabilities.temperature (an older image would drop the field) stops the
// session rather than run the turn at the default.

// temperatureRanges is the temperature range each provider kind takes, for
// the kinds a session can run on (LabEnv). Ollama and llama.cpp
// servers behind openai_compatible take 0 to 2, the OpenAI range, which is
// also the column's constraint (migration 000023).
//
// anthropic_api_key is left out on purpose (owner's decision, IMM-2219):
// the Claude models it serves take no temperature. The Agent SDK's CLI
// (0.3.322) sends one only when the model is in its own table before
// claude-opus-4-7 (claude-3-*, then claude-opus-4-0 to claude-sonnet-4-6;
// any later or unlisted model, every Claude 5 included, takes none), and
// only with thinking off, which these models do not allow. Structured
// output is the route to repeatable answers there.
var temperatureRanges = map[ProviderKind][2]float64{
	KindOllama:           {0, 2},
	KindOpenAICompatible: {0, 2},
}

// anthropicNoTemperature is why a temperature is refused on an
// anthropic_api_key provider.
const anthropicNoTemperature = "the provider's Claude models do not take a temperature; leave it out, and use output_schema for repeatable answers"

// temperatureHarnesses are the harnesses that honour a temperature. The
// Claude harness has the Agent SDK's CLI send it on the turn's main model calls
// (harnesses/claude/src/runner.ts, EXTRA_BODY_ENV).
var temperatureHarnesses = map[string]bool{
	LabHarnessClaude: true,
}

// temperatureUnsupportedReason is why a session stops when a message
// with a temperature is due and its harness's Hello did not advertise one.
const temperatureUnsupportedReason = "the message has a temperature, but the conversation's harness does not support one (its Hello did not advertise temperature), so the conversation was stopped before the message was sent"

// acceptsTemperature is whether a session on harness and a provider of
// kind can take a temperature at all (the range is checked apart). It is the
// one rule checkTemperature enforces and GET .../providers reports as
// accepts_temperature, so the two cannot drift (IMM-2403).
func acceptsTemperature(harness string, kind ProviderKind) bool {
	if !temperatureHarnesses[harness] {
		return false
	}
	_, ok := temperatureRanges[kind]
	return ok
}

// checkTemperature is nil when t is nil or p's harness and provider can
// honour it, else a 422 naming body.temperature.
func checkTemperature(p labPlan, t *float64) error {
	if t == nil {
		return nil
	}
	kind := ProviderKind(p.provider.Kind)
	if !acceptsTemperature(p.cfg.Harness, kind) {
		switch {
		case !temperatureHarnesses[p.cfg.Harness]:
			return temperatureError(fmt.Sprintf("the harness %s cannot set a temperature", p.cfg.Harness))
		case kind == KindAnthropicAPIKey:
			return temperatureError(anthropicNoTemperature)
		default:
			return temperatureError(fmt.Sprintf("a %s provider cannot take a temperature", kind))
		}
	}
	r := temperatureRanges[kind]
	if math.IsNaN(*t) || *t < r[0] || *t > r[1] {
		return temperatureError(fmt.Sprintf("temperature must be from %g to %g on a %s provider", r[0], r[1], kind))
	}
	return nil
}

// checkMessageTemperature is checkTemperature for a message to row, an
// existing session, on its harness and provider as they are now.
func (a *SessionAPI) checkMessageTemperature(ctx context.Context, row sqlc.Session, t *float64) error {
	if t == nil {
		return nil
	}
	if isSubscriptionSession(row) {
		return temperatureError("a conversation on a Claude subscription cannot take a temperature")
	}
	if !row.ProviderID.Valid {
		return temperatureError("the conversation's provider has been deleted, so a temperature cannot be checked")
	}
	// plan reads the provider as it is now, as a resume does.
	project, err := a.project(ctx, uuidString(row.ProjectID))
	if err != nil {
		return err
	}
	p, err := a.plan(ctx, project.OrganizationID, LabConfig{Harness: row.HarnessKind, ProviderID: uuidString(row.ProviderID), Model: row.Model})
	if err != nil {
		return err
	}
	return checkTemperature(p, t)
}

func temperatureError(msg string) error {
	return huma.Error422UnprocessableEntity("invalid temperature", &huma.ErrorDetail{
		Location: "body.temperature", Message: msg,
	})
}

// float8 is t as a nullable column value.
func float8(t *float64) pgtype.Float8 {
	if t == nil {
		return pgtype.Float8{}
	}
	return pgtype.Float8{Float64: *t, Valid: true}
}

// rowTemperature is a stored message's temperature, nil for none.
func rowTemperature(t pgtype.Float8) *float64 {
	if !t.Valid {
		return nil
	}
	v := t.Float64
	return &v
}
