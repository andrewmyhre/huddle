package integrations

import (
	"context"
	"errors"
	"strings"
	"sync"
	"testing"
)

// The stored layer of the global config (IMM-3040): a save is live, a refusal
// says where and never what, and the environment wins.
func TestSetStoredIsLiveAndChecked(t *testing.T) {
	ctx := context.Background()
	const secret = "s3cret-token-value"
	r := globalRegistry(t, "")
	g := LoadGlobal(ctx, r, envOf(nil), noFile)
	if _, ok := g.Config(KindGitHub); ok {
		t.Fatal("config before any save")
	}
	if err := g.SetStored(ctx, r, KindGitHub, map[string]any{"app_id": float64(7)}, map[string]string{"token": secret}); err != nil {
		t.Fatal(err)
	}
	c, ok := g.Config(KindGitHub)
	if st := g.Status(KindGitHub); !ok || c.Public["app_id"] != float64(7) || c.Secrets["token"] != secret ||
		!st.Required || !st.Present || !st.Valid || st.Source != GlobalSourceStored || st.Reason != "" || g.EnvSupplied(KindGitHub) {
		t.Fatalf("after a save: %+v %+v %v", st, c, ok)
	}

	// A second save replaces it; the first Config a reader holds is unchanged.
	held := c
	if err := g.SetStored(ctx, r, KindGitHub, map[string]any{"app_id": float64(8)}, map[string]string{"token": secret}); err != nil {
		t.Fatal(err)
	}
	if c2, _ := g.Config(KindGitHub); c2.Public["app_id"] != float64(8) || held.Public["app_id"] != float64(7) {
		t.Errorf("replace: new %v held %v", c2.Public, held.Public)
	}

	// A refused one is held invalid with the property and keyword, not the
	// value, offers no config and is listed as a problem.
	err := g.SetStored(ctx, r, KindGitHub, map[string]any{"app_id": "VALUE-NOT-AN-INT"}, map[string]string{"token": secret})
	st := g.Status(KindGitHub)
	if err != nil || st.Valid || !st.Present || st.Source != GlobalSourceStored || !strings.Contains(st.Reason, "/app_id: type") || strings.Contains(st.Reason, "VALUE-NOT-AN-INT") || strings.Contains(st.Reason, secret) {
		t.Errorf("refused: err %v status %+v", err, st)
	}
	if _, ok := g.Config(KindGitHub); ok {
		t.Error("a refused config is offered")
	}
	if p := g.Problems(); len(p) != 1 || !strings.HasPrefix(p[0], "github: ") {
		t.Errorf("problems = %v", p)
	}
	// Check says the same without storing.
	if err := Check(ctx, r, KindGitHub, map[string]any{}, map[string]string{"token": secret}); err == nil || !strings.Contains(err.Error(), "required") || strings.Contains(err.Error(), secret) {
		t.Errorf("Check = %v", err)
	}
	// A kind without the global level is not a kind to set.
	if err := g.SetStored(ctx, r, KindSlack, nil, nil); !errors.Is(err, ErrUnknownKind) {
		t.Errorf("slack = %v", err)
	}
	if err := g.ClearStored(r, KindGitHub); err != nil || g.Status(KindGitHub) != (GlobalStatus{Required: true}) || len(g.Problems()) != 0 {
		t.Errorf("clear: %v %+v %v", err, g.Status(KindGitHub), g.Problems())
	}
}

// The kind's own Validate may echo a secret; the stored reason never carries it.
func TestSetStoredRedactsTheKindsOwnMessage(t *testing.T) {
	ctx := context.Background()
	const secret = "s3cret-token-value"
	r := globalRegistry(t, "bad token")
	g := LoadGlobal(ctx, r, envOf(nil), noFile)
	if err := g.SetStored(ctx, r, KindGitHub, map[string]any{"app_id": float64(1)}, map[string]string{"token": secret}); err != nil {
		t.Fatal(err)
	}
	st := g.Status(KindGitHub)
	if st.Valid || !strings.Contains(st.Reason, "bad token") || strings.Contains(st.Reason, secret) {
		t.Errorf("reason = %q", st.Reason)
	}
	if p := strings.Join(g.Problems(), "|"); strings.Contains(p, secret) {
		t.Errorf("problems = %q", p)
	}
	if err := Check(ctx, r, KindGitHub, map[string]any{"app_id": float64(1)}, map[string]string{"token": secret}); err == nil || strings.Contains(err.Error(), secret) {
		t.Errorf("Check = %v", err)
	}
}

func TestStoredWinsOverEnvironment(t *testing.T) {
	ctx := context.Background()
	r := globalRegistry(t, "")
	g := LoadGlobal(ctx, r, envOf(map[string]string{"HUDDLE_INTEGRATION_GITHUB_CONFIG": `{"app_id":42}`, "HUDDLE_INTEGRATION_GITHUB_SECRETS": `{"token":"from-env"}`}), noFile)
	// Until a row is read the environment's value is the one in use, as a seed.
	c, _ := g.Config(KindGitHub)
	if st := g.Status(KindGitHub); c.Secrets["token"] != "from-env" || st.Source != GlobalSourceSeed || st.EnvIgnored || !g.EnvSupplied(KindGitHub) {
		t.Fatalf("env seed: %+v %+v", st, c)
	}
	if seed, ok := g.EnvSeed(KindGitHub); !ok || seed.Secrets["token"] != "from-env" {
		t.Fatalf("EnvSeed = %+v %v", seed, ok)
	}
	// A stored value displaces it and the environment is reported as ignored.
	if err := g.SetStored(ctx, r, KindGitHub, map[string]any{"app_id": float64(1)}, map[string]string{"token": "stored"}); err != nil {
		t.Fatalf("SetStored over env = %v", err)
	}
	c, _ = g.Config(KindGitHub)
	if st := g.Status(KindGitHub); c.Secrets["token"] != "stored" || st.Source != GlobalSourceStored || !st.EnvIgnored {
		t.Errorf("stored did not win: %+v %+v", st, c)
	}
	if d := g.EnvDiffers(KindGitHub, map[string]any{"app_id": float64(1)}, []string{"token"}); d != "config" {
		t.Errorf("EnvDiffers = %q, want config", d)
	}
	// A seeded row identical to the environment is not "ignored".
	if err := g.SetSeeded(ctx, r, KindGitHub, map[string]any{"app_id": float64(42)}, map[string]string{"token": "from-env"}); err != nil {
		t.Fatal(err)
	}
	if st := g.Status(KindGitHub); st.Source != GlobalSourceSeed || st.EnvIgnored {
		t.Errorf("identical seed row: %+v", st)
	}
	// Deleting the row returns to the environment's value.
	if err := g.SetStored(ctx, r, KindGitHub, map[string]any{"app_id": float64(1)}, map[string]string{"token": "stored"}); err != nil {
		t.Fatal(err)
	}
	if err := g.ClearStored(r, KindGitHub); err != nil {
		t.Fatal(err)
	}
	c, _ = g.Config(KindGitHub)
	if st := g.Status(KindGitHub); c.Secrets["token"] != "from-env" || st.Source != GlobalSourceSeed || !st.Valid {
		t.Errorf("after ClearStored: %+v %+v", st, c)
	}
	// An unreadable row is held invalid, never replaced by the environment.
	g.MarkUnreadable(KindGitHub, "the stored config could not be read")
	if _, ok := g.Config(KindGitHub); ok || g.Status(KindGitHub).Valid || !g.Status(KindGitHub).EnvIgnored {
		t.Errorf("unreadable row: %+v", g.Status(KindGitHub))
	}
	// An invalid environment value has no seed, and says why.
	g = LoadGlobal(ctx, r, envOf(map[string]string{"HUDDLE_INTEGRATION_GITHUB_CONFIG": `{"app_id":"x"}`, "HUDDLE_INTEGRATION_GITHUB_SECRETS": `{"token":"tok-value-1"}`}), noFile)
	if st := g.Status(KindGitHub); st.Valid || st.Source != GlobalSourceSeed || !strings.Contains(st.Reason, "/app_id: type") || !g.EnvSupplied(KindGitHub) {
		t.Errorf("invalid env = %+v", st)
	}
	if _, ok := g.EnvSeed(KindGitHub); ok {
		t.Error("an invalid environment value must not be a seed")
	}
	if err := g.SetStored(ctx, r, KindGitHub, map[string]any{"app_id": float64(1)}, map[string]string{"token": "stored"}); err != nil {
		t.Errorf("SetStored over an invalid env = %v", err)
	}
	if st := g.Status(KindGitHub); !st.Valid || st.Source != GlobalSourceStored {
		t.Errorf("stored over invalid env = %+v", st)
	}
}

// Readers and a writer at once: run with -race.
func TestSetStoredIsSafeForConcurrentReaders(t *testing.T) {
	ctx := context.Background()
	r := globalRegistry(t, "")
	g := LoadGlobal(ctx, r, envOf(nil), noFile)
	var wg sync.WaitGroup
	for i := 0; i < 4; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for j := 0; j < 200; j++ {
				if c, ok := g.Config(KindGitHub); ok {
					_ = c.Public["app_id"]
					_ = c.Secrets["token"]
				}
				_ = g.Status(KindGitHub)
				_ = g.Problems()
			}
		}()
	}
	for j := 0; j < 100; j++ {
		_ = g.SetStored(ctx, r, KindGitHub, map[string]any{"app_id": float64(j)}, map[string]string{"token": "t"})
	}
	wg.Wait()
	if c, ok := g.Config(KindGitHub); !ok || c.Public["app_id"] != float64(99) {
		t.Errorf("final = %+v %v", c, ok)
	}
}
