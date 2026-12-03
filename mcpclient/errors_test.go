package mcpclient

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"testing"
)

// ErrCredentialBusy passes through authHeaders as itself, so a caller can tell
// "renew later" from "connect again" (IMM-2674).
func TestAuthHeadersKeepsCredentialBusy(t *testing.T) {
	busy := CredentialsFunc(func(context.Context, bool) (http.Header, error) {
		return nil, fmt.Errorf("%w: wrapped", ErrCredentialBusy)
	})
	if _, err := authHeaders(context.Background(), busy, true); !errors.Is(err, ErrCredentialBusy) || errors.Is(err, ErrNeedsAuth) {
		t.Fatalf("busy: %v", err)
	}
	other := CredentialsFunc(func(context.Context, bool) (http.Header, error) { return nil, errors.New("secret detail") })
	if _, err := authHeaders(context.Background(), other, true); !errors.Is(err, ErrNeedsAuth) || strings.Contains(err.Error(), "secret detail") {
		t.Fatalf("other: %v", err)
	}
}
