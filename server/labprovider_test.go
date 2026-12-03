package server

import (
	"strings"
	"testing"

	harnessv1 "github.com/andrewmyhre/huddle/harness/gen/harnessv1"
)

// These tests cover the provider-error cap (IMM-2103): a turn whose provider
// keeps failing ends the run with end_reason provider_errors instead of
// running to the deadline. They use the session rig of labsession_test.go.

// TestLabProviderErrorTextAndScrub: the summary line names the message, or
// the kind and status when the harness sent none, with the credential
// scrubbed out of it and out of the cap's error.
func TestLabProviderErrorTextAndScrub(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		pe   *harnessv1.ProviderError
		want string
	}{
		{&harnessv1.ProviderError{StatusCode: 502, Kind: "server_error", Message: "bad gateway"}, "provider error: bad gateway"},
		{&harnessv1.ProviderError{StatusCode: 502, Kind: "server_error"}, "provider error: server_error, HTTP 502"},
		{&harnessv1.ProviderError{Kind: "unknown"}, "provider error: unknown"},
		{&harnessv1.ProviderError{StatusCode: 429}, "provider error: HTTP 429"},
		{&harnessv1.ProviderError{}, "provider error"},
	} {
		if got := labProviderErrorText(tc.pe); got != tc.want {
			t.Errorf("labProviderErrorText(%v) = %q, want %q", tc.pe, got, tc.want)
		}
	}

	scrub := newLabScrubber([]byte(labSecret))
	c := newLabCounter()
	c.add(agentEvent("main", 1, &harnessv1.ProviderError{Message: "key " + labSecret + " refused"}), scrub)
	if want := "provider error: key " + labRedacted + " refused"; c.lastProvider != want || len(c.s.Errors) != 1 || c.s.Errors[0] != want {
		t.Errorf("last = %q, errors = %q, want %q", c.lastProvider, c.s.Errors, want)
	}
	if strings.Contains(c.lastProvider, labSecret) {
		t.Error("the credential leaked into the provider error")
	}
}
