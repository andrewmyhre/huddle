// Copyright Immutable Software LLC
// SPDX-License-Identifier: AGPL-3.0-only

package runtime

import (
	"encoding/json"
	"os"
	"testing"
)

// TestSubscriptionEnvWithheldMatchesTheFixture: the Go list and the harness's
// (harnesses/claude/src/subscription.test.ts) both read this fixture, so they
// cannot drift apart.
func TestSubscriptionEnvWithheldMatchesTheFixture(t *testing.T) {
	b, err := os.ReadFile("testdata/subscription-env.json")
	if err != nil {
		t.Fatal(err)
	}
	var fx struct{ Withheld, Allowed []string }
	if err := json.Unmarshal(b, &fx); err != nil {
		t.Fatal(err)
	}
	if len(fx.Withheld) < 10 || len(fx.Allowed) < 5 {
		t.Fatalf("fixture has %d withheld and %d allowed names", len(fx.Withheld), len(fx.Allowed))
	}
	for _, n := range fx.Withheld {
		if !SubscriptionEnvWithheld(n) {
			t.Errorf("%s is not withheld", n)
		}
	}
	for _, n := range fx.Allowed {
		if SubscriptionEnvWithheld(n) {
			t.Errorf("%s is withheld", n)
		}
	}
}
