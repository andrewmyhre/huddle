package mcpauth

import (
	"fmt"
	"log/slog"
)

const redacted = "[REDACTED]"

func mark(s string) string {
	if s == "" {
		return "unset"
	}
	return redacted
}

// String redacts every secret: tokens, client secret.
func (s State) String() string {
	return fmt.Sprintf("mcpauth.State{resource:%q issuer:%q client_id:%q auth_method:%q dynamic:%t access_token:%s refresh_token:%s client_secret:%s expiry:%s}",
		s.Resource, s.Issuer, s.ClientID, s.AuthMethod, s.Dynamic, mark(s.AccessToken), mark(s.RefreshToken), mark(s.ClientSecret), s.Expiry.Format("2006-01-02T15:04:05Z07:00"))
}

// GoString makes %#v redact as well.
func (s State) GoString() string { return s.String() }

// LogValue makes a slog attribute redact as well.
func (s State) LogValue() slog.Value { return slog.StringValue(s.String()) }

// String redacts the PKCE verifier and the state.
func (p Pending) String() string {
	return fmt.Sprintf("mcpauth.Pending{server:%q state:%s verifier:%s}", p.ServerID, mark(p.State), mark(p.Verifier))
}

// GoString makes %#v redact as well.
func (p Pending) GoString() string { return p.String() }

// LogValue makes a slog attribute redact as well.
func (p Pending) LogValue() slog.Value { return slog.StringValue(p.String()) }
