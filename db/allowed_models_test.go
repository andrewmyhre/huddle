package db

import (
	"testing"

	sqlc "github.com/andrewmyhre/huddle/db/sqlc"
)

// TestModelAllowed pins the rule: no list, or an empty one, allows every
// model; otherwise only an exact listed id is allowed. No empty model id is.
func TestModelAllowed(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name    string
		allowed []string
		model   string
		want    bool
	}{
		{"nil list allows every model", nil, "gpt-4", true},
		{"empty list allows every model", []string{}, "gpt-4", true},
		{"empty model with no list", nil, "", false},
		{"listed id", []string{"gpt-4", "gpt-4o"}, "gpt-4o", true},
		{"unlisted id", []string{"gpt-4"}, "gpt-4o", false},
		{"prefix is not a match", []string{"gpt-4"}, "gpt-4-turbo", false},
		{"case matters", []string{"GPT-4"}, "gpt-4", false},
		{"empty model", []string{"gpt-4"}, "", false},
	} {
		if got := ModelAllowed(c.allowed, c.model); got != c.want {
			t.Errorf("%s: ModelAllowed(%q, %q) = %v, want %v", c.name, c.allowed, c.model, got, c.want)
		}
	}
}

// TestProviderModelAllowed pins the row form: NULL and an empty array
// allow every model, a malformed column allows nothing (fails closed), and a
// stored list allows only its ids.
func TestProviderModelAllowed(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name   string
		stored []byte
		model  string
		want   bool
	}{
		{"NULL allows every model", nil, "gpt-4", true},
		{"stored empty array allows every model", []byte(`[]`), "gpt-4", true},
		{"malformed allows nothing", []byte(`{"gpt-4":true}`), "gpt-4", false},
		{"a JSON string allows nothing", []byte(`"gpt-4"`), "gpt-4", false},
		{"listed id", []byte(`["gpt-4","claude-3"]`), "claude-3", true},
		{"unlisted id", []byte(`["gpt-4"]`), "claude-3", false},
	} {
		if got := ProviderModelAllowed(sqlc.Provider{AllowedModels: c.stored}, c.model); got != c.want {
			t.Errorf("%s: ProviderModelAllowed(%s, %q) = %v, want %v", c.name, c.stored, c.model, got, c.want)
		}
	}
}
