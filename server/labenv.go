package server

import (
	"errors"
	"fmt"
	"strings"

	"github.com/andrewmyhre/huddle/db"
	sqlc "github.com/andrewmyhre/huddle/db/sqlc"
)

// Errors LabEnv returns. Each names the provider and, where relevant, the
// model or kind, but never the credential: the credential is the one value
// the harness env is built from, and a caller is expected to be able to log
// or serve an error from here.
var (
	// ErrLabNoModel is returned when no model is requested.
	ErrLabNoModel = errors.New("no model")

	// ErrLabModelNotAllowed is returned when the provider's allowed models
	// list excludes the requested model.
	ErrLabModelNotAllowed = errors.New("model not allowed for the provider")

	// ErrLabNoCredential is returned when the harness would need the
	// provider's credential and the provider has none stored.
	ErrLabNoCredential = errors.New("provider has no credential stored")

	// ErrLabNoBaseURL is returned when the harness would need the provider's
	// base URL and the provider row has none.
	ErrLabNoBaseURL = errors.New("provider has no base URL")

	// ErrLabUnsupportedKind is returned for provider kinds the harness lab
	// cannot map to a harness environment.
	ErrLabUnsupportedKind = errors.New("provider kind is not supported by the harness lab")
)

// labOllamaKey is the fixed dummy value for ANTHROPIC_API_KEY when the
// harness runs against Ollama. The Claude SDK requires the variable to be
// set; Ollama ignores its value. It is never a real credential.
const labOllamaKey = "ollama"

// labDummyKey is ANTHROPIC_API_KEY for an openai_compatible provider with
// no stored credential (llama-swap needs none). The SDK requires the
// variable to be set. It is never a real credential.
const labDummyKey = "no-credential"

// labNoMidConvSystem is CLAUDE_CODE_MODEL_CAPABILITIES for an
// openai_compatible provider (IMM-2104). Agent SDK 0.3.322 sends part of its
// context (the "# Environment" block) as a {role:"system"} message after the
// first user turn, for any model it does not know. llama.cpp renders the
// request through the model's chat template, and Qwen's template raises
// "System message must be at the beginning", so every /v1/messages call was
// a 500 before decoding. Turning the capability off makes the SDK fold that
// block into the first user message instead (measured against llama-swap
// with qwen38-27b-general: 500 without it, 200 with it). The variable is the
// SDK's own override list, "cap,-cap" with "-" meaning off.
const labNoMidConvSystem = "-mid_conv_system"

// labAnthropicBaseURL turns an openai_compatible base URL into the one the
// Claude SDK wants. Such URLs conventionally end in /v1, and the SDK appends
// /v1/messages itself, so a trailing /v1 (with or without a slash after it)
// is removed, as is any trailing slash.
func labAnthropicBaseURL(base string) string {
	b := strings.TrimRight(base, "/")
	b = strings.TrimSuffix(b, "/v1")
	return strings.TrimRight(b, "/")
}

// labToolSearchEnv is the harness variable that turns tool search off for a
// provider that is not Anthropic's own API (IMM-2835). The harness reads it
// as HUDDLE_TOOL_SEARCH in harnesses/claude/src/env.ts.
const (
	labToolSearchEnv = "HUDDLE_TOOL_SEARCH"
	labToolSearchOff = "off"
)

// LabEnv maps a provider row to the environment variables the Claude
// harness runs with for that provider and model: the credential and base
// URL the SDK reads (ANTHROPIC_API_KEY, ANTHROPIC_BASE_URL) and the
// harness's own HUDDLE_MODEL and HUDDLE_PROVIDER.
//
// credential is the provider's decrypted credential, as
// ProviderAPI.Credential returns it; an empty value is the "no credential
// stored" state.
//
// The model is validated against the provider's allowed models
// (db.ProviderModelAllowed) before any env value is built, and a model or
// kind the harness cannot run is refused rather than guessed at.
func LabEnv(p sqlc.Provider, credential []byte, model string) (map[string]string, error) {
	if model == "" {
		return nil, fmt.Errorf("%w: %q", ErrLabNoModel, p.Name)
	}
	if !db.ProviderModelAllowed(p, model) {
		return nil, fmt.Errorf("%w: %q on %q", ErrLabModelNotAllowed, model, p.Name)
	}
	switch ProviderKind(p.Kind) {
	case KindAnthropicAPIKey:
		if len(credential) == 0 {
			return nil, fmt.Errorf("%w: %q", ErrLabNoCredential, p.Name)
		}
		env := map[string]string{
			"ANTHROPIC_API_KEY": string(credential),
			"HUDDLE_MODEL":      model,
			"HUDDLE_PROVIDER":   "anthropic",
		}
		// The SDK already targets the default API; only override it when
		// the provider points somewhere else.
		if p.BaseUrl != "" && p.BaseUrl != defaultBaseURLs[KindAnthropicAPIKey] {
			env["ANTHROPIC_BASE_URL"] = p.BaseUrl
			// Only Anthropic's own API takes the tool_reference blocks
			// tool search produces; a relay may front a llama.cpp
			// server whose chat template refuses them (IMM-2835).
			env[labToolSearchEnv] = labToolSearchOff
		}
		return env, nil
	case KindOllama:
		if p.BaseUrl == "" {
			return nil, fmt.Errorf("%w: %q", ErrLabNoBaseURL, p.Name)
		}
		return map[string]string{
			"ANTHROPIC_BASE_URL": p.BaseUrl,
			"ANTHROPIC_API_KEY":  labOllamaKey,
			"HUDDLE_MODEL":       model,
			"HUDDLE_PROVIDER":    "ollama",
		}, nil
	case KindOpenAICompatible:
		base := labAnthropicBaseURL(p.BaseUrl)
		if base == "" {
			return nil, fmt.Errorf("%w: %q", ErrLabNoBaseURL, p.Name)
		}
		key := labDummyKey
		if len(credential) > 0 {
			key = string(credential)
		}
		return map[string]string{
			"ANTHROPIC_BASE_URL":             base,
			"ANTHROPIC_API_KEY":              key,
			"CLAUDE_CODE_MODEL_CAPABILITIES": labNoMidConvSystem,
			"HUDDLE_MODEL":                   model,
			"HUDDLE_PROVIDER":                string(KindOpenAICompatible),
		}, nil
	default:
		return nil, fmt.Errorf("%w: %q", ErrLabUnsupportedKind, p.Kind)
	}
}
