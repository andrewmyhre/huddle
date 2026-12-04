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
		!st.Required || !st.Present || !st.Valid || st.Source != GlobalSourceStored || st.Reason != "" || g.SetByDeployment(KindGitHub) {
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

func TestEnvironmentWinsOverStored(t *testing.T) {
	ctx := context.Background()
	r := globalRegistry(t, "")
	g := LoadGlobal(ctx, r, envOf(map[string]string{"HUDDLE_INTEGRATION_GITHUB_CONFIG": `{"app_id":42}`, "HUDDLE_INTEGRATION_GITHUB_SECRETS": `{"token":"from-env"}`}), noFile)
	if err := g.SetStored(ctx, r, KindGitHub, map[string]any{"app_id": float64(1)}, map[string]string{"token": "stored"}); !errors.Is(err, ErrSetByDeployment) {
		t.Fatalf("SetStored over env = %v", err)
	}
	if err := g.ClearStored(r, KindGitHub); !errors.Is(err, ErrSetByDeployment) {
		t.Fatalf("ClearStored over env = %v", err)
	}
	c, _ := g.Config(KindGitHub)
	if st := g.Status(KindGitHub); c.Secrets["token"] != "from-env" || st.Source != GlobalSourceEnv || !g.SetByDeployment(KindGitHub) {
		t.Errorf("env was displaced: %+v %+v", st, c)
	}
	// An env config that is itself invalid still wins, and says why.
	g = LoadGlobal(ctx, r, envOf(map[string]string{"HUDDLE_INTEGRATION_GITHUB_CONFIG": `{"app_id":"x"}`, "HUDDLE_INTEGRATION_GITHUB_SECRETS": `{"token":"tok-value-1"}`}), noFile)
	if st := g.Status(KindGitHub); st.Valid || st.Source != GlobalSourceEnv || !strings.Contains(st.Reason, "/app_id: type") || !g.SetByDeployment(KindGitHub) {
		t.Errorf("invalid env = %+v", st)
	}
	if err := g.SetStored(ctx, r, KindGitHub, map[string]any{"app_id": float64(1)}, map[string]string{"token": "stored"}); !errors.Is(err, ErrSetByDeployment) {
		t.Errorf("SetStored over an invalid env = %v", err)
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
