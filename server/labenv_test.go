package server

import (
	"bytes"
	"encoding/json"
	"errors"
	"log/slog"
	"strings"
	"testing"

	sqlc "github.com/andrewmyhre/huddle/db/sqlc"
)

func modelsJSON(t *testing.T, models ...string) []byte {
	t.Helper()
	b, err := json.Marshal(models)
	if err != nil {
		t.Fatalf("marshal %v: %v", models, err)
	}
	return b
}

func TestLabEnv(t *testing.T) {
	t.Parallel()
	anthropicDefault := defaultBaseURLs[KindAnthropicAPIKey]
	cases := []struct {
		name       string
		row        sqlc.Provider
		credential []byte
		model      string
		want       map[string]string
		wantErr    error
	}{
		{
			name:       "anthropic default base URL",
			row:        sqlc.Provider{Name: "prod", Kind: "anthropic_api_key", BaseUrl: anthropicDefault},
			credential: []byte("sk-ant-test"), model: "claude-x",
			want: map[string]string{
				"ANTHROPIC_API_KEY": "sk-ant-test",
				"HUDDLE_MODEL":      "claude-x",
				"HUDDLE_PROVIDER":   "anthropic",
			},
		},
		{
			name:       "anthropic custom base URL",
			row:        sqlc.Provider{Name: "relay", Kind: "anthropic_api_key", BaseUrl: "https://relay.example"},
			credential: []byte("sk-ant-test"), model: "claude-x",
			want: map[string]string{
				"ANTHROPIC_API_KEY":  "sk-ant-test",
				"ANTHROPIC_BASE_URL": "https://relay.example",
				"HUDDLE_MODEL":       "claude-x",
				"HUDDLE_PROVIDER":    "anthropic",
				"HUDDLE_TOOL_SEARCH": "off",
			},
		},
		{
			name:       "anthropic empty base URL keeps tool search",
			row:        sqlc.Provider{Name: "bare", Kind: "anthropic_api_key"},
			credential: []byte("sk-ant-test"), model: "claude-x",
			want: map[string]string{
				"ANTHROPIC_API_KEY": "sk-ant-test",
				"HUDDLE_MODEL":      "claude-x",
				"HUDDLE_PROVIDER":   "anthropic",
			},
		},
		{
			name:       "anthropic model in the allowed list",
			row:        sqlc.Provider{Name: "prod", Kind: "anthropic_api_key", BaseUrl: anthropicDefault, AllowedModels: modelsJSON(t, "claude-x", "claude-y")},
			credential: []byte("sk-ant-test"), model: "claude-x",
			want: map[string]string{
				"ANTHROPIC_API_KEY": "sk-ant-test",
				"HUDDLE_MODEL":      "claude-x",
				"HUDDLE_PROVIDER":   "anthropic",
			},
		},
		{
			name:       "anthropic without a credential",
			row:        sqlc.Provider{Name: "empty", Kind: "anthropic_api_key", BaseUrl: anthropicDefault},
			credential: nil, model: "claude-x",
			wantErr: ErrLabNoCredential,
		},
		{
			name:       "model not allowed",
			row:        sqlc.Provider{Name: "prod", Kind: "anthropic_api_key", BaseUrl: anthropicDefault, AllowedModels: modelsJSON(t, "claude-y")},
			credential: []byte("sk-ant-test"), model: "claude-x",
			wantErr: ErrLabModelNotAllowed,
		},
		{
			name:       "no model",
			row:        sqlc.Provider{Name: "prod", Kind: "anthropic_api_key", BaseUrl: anthropicDefault},
			credential: []byte("sk-ant-test"), model: "",
			wantErr: ErrLabNoModel,
		},
		{
			name:       "ollama",
			row:        sqlc.Provider{Name: "local", Kind: "ollama", BaseUrl: "http://ollama:11434"},
			credential: nil, model: "qwen",
			want: map[string]string{
				"ANTHROPIC_BASE_URL": "http://ollama:11434",
				"ANTHROPIC_API_KEY":  labOllamaKey,
				"HUDDLE_MODEL":       "qwen",
				"HUDDLE_PROVIDER":    "ollama",
			},
		},
		{
			name:       "ollama model in the allowed list",
			row:        sqlc.Provider{Name: "local", Kind: "ollama", BaseUrl: "http://ollama:11434", AllowedModels: modelsJSON(t, "qwen")},
			credential: nil, model: "qwen",
			want: map[string]string{
				"ANTHROPIC_BASE_URL": "http://ollama:11434",
				"ANTHROPIC_API_KEY":  labOllamaKey,
				"HUDDLE_MODEL":       "qwen",
				"HUDDLE_PROVIDER":    "ollama",
			},
		},
		{
			name:       "ollama without a base URL",
			row:        sqlc.Provider{Name: "local", Kind: "ollama"},
			credential: nil, model: "qwen",
			wantErr: ErrLabNoBaseURL,
		},
		{
			name:       "openai_compatible llama-swap, trailing /v1 removed, no credential",
			row:        sqlc.Provider{Name: "llama.cpp", Kind: "openai_compatible", BaseUrl: "http://192.168.77.11:9100/v1"},
			credential: nil, model: "qwen3",
			want: map[string]string{
				"ANTHROPIC_BASE_URL": "http://192.168.77.11:9100",
				"ANTHROPIC_API_KEY":  labDummyKey,
				"HUDDLE_MODEL":       "qwen3",
				"HUDDLE_PROVIDER":    "openai_compatible",
				// IMM-2104: the literal, not the constant, so a typo in
				// the SDK's capability name fails here.
				"CLAUDE_CODE_MODEL_CAPABILITIES": "-mid_conv_system",
			},
		},
		{
			name:       "openai_compatible trailing /v1/ and credential set",
			row:        sqlc.Provider{Name: "llama.cpp", Kind: "openai_compatible", BaseUrl: "http://swap:9100/v1/"},
			credential: []byte("swap-key-123"), model: "qwen3",
			want: map[string]string{
				"ANTHROPIC_BASE_URL": "http://swap:9100",
				"ANTHROPIC_API_KEY":  "swap-key-123",
				"HUDDLE_MODEL":       "qwen3",
				"HUDDLE_PROVIDER":    "openai_compatible",
				// IMM-2104: the literal, not the constant, so a typo in
				// the SDK's capability name fails here.
				"CLAUDE_CODE_MODEL_CAPABILITIES": "-mid_conv_system",
			},
		},
		{
			name:       "openai_compatible without /v1 kept as given",
			row:        sqlc.Provider{Name: "llama.cpp", Kind: "openai_compatible", BaseUrl: "http://swap:9100/v1beta"},
			credential: nil, model: "qwen3",
			want: map[string]string{
				"ANTHROPIC_BASE_URL": "http://swap:9100/v1beta",
				"ANTHROPIC_API_KEY":  labDummyKey,
				"HUDDLE_MODEL":       "qwen3",
				"HUDDLE_PROVIDER":    "openai_compatible",
				// IMM-2104: the literal, not the constant, so a typo in
				// the SDK's capability name fails here.
				"CLAUDE_CODE_MODEL_CAPABILITIES": "-mid_conv_system",
			},
		},
		{
			name:       "openai_compatible model not allowed",
			row:        sqlc.Provider{Name: "llama.cpp", Kind: "openai_compatible", BaseUrl: "http://swap:9100/v1", AllowedModels: modelsJSON(t, "qwen3")},
			credential: nil, model: "llama4",
			wantErr: ErrLabModelNotAllowed,
		},
		{
			name:       "openai_compatible without a base URL",
			row:        sqlc.Provider{Name: "llama.cpp", Kind: "openai_compatible"},
			credential: nil, model: "qwen3",
			wantErr: ErrLabNoBaseURL,
		},
		{
			name:       "corrupt allowed list fails closed",
			row:        sqlc.Provider{Name: "prod", Kind: "anthropic_api_key", BaseUrl: anthropicDefault, AllowedModels: []byte(`not json`)},
			credential: []byte("sk-ant-test"), model: "claude-x",
			wantErr: ErrLabModelNotAllowed,
		},
		{
			name:       "unsupported kind",
			row:        sqlc.Provider{Name: "llm", Kind: "litellm", BaseUrl: "http://litellm:4000"},
			credential: []byte("token"), model: "any",
			wantErr: ErrLabUnsupportedKind,
		},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			got, err := LabEnv(c.row, c.credential, c.model)
			if c.wantErr != nil && got != nil {
				t.Errorf("env %v returned alongside an error", got)
			}
			if c.wantErr != nil {
				if !errors.Is(err, c.wantErr) {
					t.Fatalf("error %v, want %v", err, c.wantErr)
				}
				return
			}
			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			if len(got) != len(c.want) {
				t.Fatalf("env %v, want %v", got, c.want)
			}
			for k, v := range c.want {
				if got[k] != v {
					t.Errorf("env[%q] = %q, want %q (env %v)", k, got[k], v, got)
				}
			}
		})
	}
}

// TestLabEnvErrorsNeverCarryTheCredential: a caller may log or serve the
// error, so no failure may quote the credential.
func TestLabEnvErrorsNeverCarryTheCredential(t *testing.T) {
	// Serial: replaces the process-wide slog default.
	secret := "sk-ant-super-secret-credential"
	cases := []struct {
		name       string
		row        sqlc.Provider
		credential []byte
		model      string
	}{
		{
			name:       "model not allowed",
			row:        sqlc.Provider{Name: "prod", Kind: "anthropic_api_key", BaseUrl: "https://api.anthropic.com", AllowedModels: []byte(`["other"]`)},
			credential: []byte(secret),
			model:      "claude-x",
		},
		{
			name:       "unsupported kind",
			row:        sqlc.Provider{Name: "llm", Kind: "litellm", BaseUrl: "http://litellm:4000"},
			credential: []byte(secret),
			model:      "any",
		},
		{
			name:       "no model",
			row:        sqlc.Provider{Name: "prod", Kind: "anthropic_api_key", BaseUrl: "https://api.anthropic.com"},
			credential: []byte(secret),
			model:      "",
		},
		{
			name:  "no credential",
			row:   sqlc.Provider{Name: "prod", Kind: "anthropic_api_key", BaseUrl: "https://api.anthropic.com"},
			model: "claude-x",
		},
		{
			name:       "openai_compatible model not allowed",
			row:        sqlc.Provider{Name: "llama.cpp", Kind: "openai_compatible", BaseUrl: "http://swap:9100/v1", AllowedModels: []byte(`["other"]`)},
			credential: []byte(secret),
			model:      "qwen3",
		},
		{
			name:       "openai_compatible no base URL",
			row:        sqlc.Provider{Name: "llama.cpp", Kind: "openai_compatible"},
			credential: []byte(secret),
			model:      "qwen3",
		},
	}
	// LabEnv logs nothing today; capture the default logger anyway so a
	// future log line that quotes the credential fails here.
	var logs bytes.Buffer
	prev := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&logs, &slog.HandlerOptions{Level: slog.LevelDebug})))
	t.Cleanup(func() { slog.SetDefault(prev) })
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			_, err := LabEnv(c.row, c.credential, c.model)
			if err == nil {
				t.Fatal("expected an error")
			}
			for e := err; e != nil; e = errors.Unwrap(e) {
				if strings.Contains(e.Error(), secret) {
					t.Errorf("error carries the credential: %v", e)
				}
			}
			if strings.Contains(err.Error(), "sk-") {
				t.Errorf("error quotes credential material: %v", err)
			}
		})
	}
	// Successful mappings must not log it either.
	for _, kind := range []string{"anthropic_api_key", "openai_compatible"} {
		if _, err := LabEnv(sqlc.Provider{Name: "ok", Kind: kind, BaseUrl: "http://x:1/v1"}, []byte(secret), "m"); err != nil {
			t.Fatalf("%s: %v", kind, err)
		}
	}
	if strings.Contains(logs.String(), secret) {
		t.Errorf("log output carries the credential: %s", logs.String())
	}
}
