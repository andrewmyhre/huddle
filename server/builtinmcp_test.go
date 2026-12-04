package server

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"os"
	"regexp"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5/pgtype"

	harnessv1 "github.com/andrewmyhre/huddle/harness/gen/harnessv1"
	"github.com/andrewmyhre/huddle/integrations"
)

// TestBuiltinNamesAreReserved: no project server can take a built-in name,
// and a near name stays fair.
func TestBuiltinNamesAreReserved(t *testing.T) {
	for _, n := range []string{"huddle_mail", "huddle_github", "huddle_slack", "huddle_google"} {
		err := validateMCPName(n)
		if err == nil || !strings.Contains(err.Error(), "reserved") {
			t.Errorf("validateMCPName(%q) = %v, want a reserved refusal", n, err)
		}
	}
	for _, n := range []string{"huddle_mails", "huddle_githubx", "slack"} {
		if err := validateMCPName(n); err != nil {
			t.Errorf("validateMCPName(%q) = %v, want ok", n, err)
		}
	}
}

// TestBuiltinRegistryRefusesUnreservedAndDuplicate: a built-in server must
// hold a reserved name, once.
func TestBuiltinRegistryRefusesUnreservedAndDuplicate(t *testing.T) {
	b := newBuiltinMCPRegistry()
	s := &stubBuiltin{}
	if err := b.register("my_server", s); err == nil {
		t.Error("registered an unreserved name")
	}
	if err := b.register("huddle_slack", s); err != nil {
		t.Fatal(err)
	}
	if err := b.register("huddle_slack", s); err == nil {
		t.Error("registered a name twice")
	}
	if err := b.register("huddle_github", nil); err == nil {
		t.Error("registered nil")
	}
}

type stubBuiltin struct {
	on    bool
	calls []BuiltinMCPCall
}

func (s *stubBuiltin) Enabled(context.Context, pgtype.UUID) (bool, error) { return s.on, nil }
func (s *stubBuiltin) List(context.Context, pgtype.UUID) (string, error) {
	return `[{"name":"ping"}]`, nil
}
func (s *stubBuiltin) Call(_ context.Context, c BuiltinMCPCall) BuiltinMCPResult {
	s.calls = append(s.calls, c)
	return BuiltinMCPResult{Text: "pong " + c.Tool}
}

// TestMailToolsListIsPinned: the tools/list answer is byte-for-byte what it
// was before the dispatch was generalised.
func TestMailToolsListIsPinned(t *testing.T) {
	sum := sha256.Sum256([]byte(huddleMailToolsJSON))
	const want = "9088636eae19d4475801ec44fe42531ecc7e0092b5ba17d718fd1966fd76dffe"
	if got := hex.EncodeToString(sum[:]); got != want {
		t.Fatalf("huddleMailToolsJSON sha256 = %s, want %s", got, want)
	}
	rig := newMCPRig(t)
	mail := newMailRig(t)
	_, s := rig.mailRun(t, mail, HuddleMailServer)
	s.send(mcpListMsg("l1", HuddleMailServer))
	if l := s.waitMCPList(t, "l1"); l.GetToolsJson() != huddleMailToolsJSON {
		t.Fatalf("proxy list = %q", l.GetToolsJson())
	}
}

// stubIntegration is an integration that provides tools as huddle_slack.
type stubIntegration struct{ seen []integrations.Call }

func (*stubIntegration) Kind() string                              { return integrations.KindSlack }
func (*stubIntegration) Display() integrations.Display             { return integrations.Display{} }
func (*stubIntegration) Levels() []integrations.Level              { return nil }
func (*stubIntegration) Schema(integrations.Level) json.RawMessage { return nil }
func (*stubIntegration) Requires() []integrations.Kind             { return nil }
func (*stubIntegration) Validate(context.Context, integrations.Level, integrations.Config) error {
	return nil
}
func (*stubIntegration) Test(context.Context, integrations.Host, integrations.Config) (integrations.TestResult, error) {
	return integrations.TestResult{}, nil
}
func (*stubIntegration) AuthModel() integrations.AuthModel { return integrations.AuthKeys }
func (*stubIntegration) ServerName() string                { return "huddle_slack" }
func (*stubIntegration) Tools(context.Context, integrations.Host, integrations.Call) ([]integrations.Tool, error) {
	return []integrations.Tool{{Name: "post", Description: "Post.", InputSchema: []byte(`{"type":"object"}`)}}, nil
}
func (s *stubIntegration) CallTool(_ context.Context, _ integrations.Host, c integrations.Call, name string, args []byte) (integrations.ToolResult, error) {
	s.seen = append(s.seen, c)
	return integrations.ToolResult{Content: []byte("posted " + string(args))}, nil
}

// TestToolProviderIsServedThroughTheSameDispatch: an integration's tools and
// huddle_mail go through the one proxy path, and neither touches the remote
// client.
func TestToolProviderIsServedThroughTheSameDispatch(t *testing.T) {
	rig := newMCPRig(t)
	mail := newMailRig(t)
	si := &stubIntegration{}
	reg := integrations.NewRegistry()
	if err := reg.Register(si); err != nil {
		t.Fatal(err)
	}
	_, s := rig.mailRun(t, mail, HuddleMailServer, "huddle_slack")
	if err := rig.runner.builtins.addIntegrations(reg, nil, func(_ context.Context, kind string, _ pgtype.UUID) (bool, error) {
		return kind == integrations.KindSlack, nil
	}); err != nil {
		t.Fatal(err)
	}
	if got := strings.Join(rig.runner.builtins.names(), ","); got != "huddle_mail,huddle_slack" {
		t.Fatalf("built-ins = %s", got)
	}
	s.send(mcpListMsg("l1", "huddle_slack"))
	l := s.waitMCPList(t, "l1")
	if l.GetError() != "" || l.GetToolsJson() != `[{"name":"post","description":"Post.","inputSchema":{"type":"object"}}]` {
		t.Fatalf("list = %+v", l)
	}
	s.send(mcpCallMsg("c1", "huddle_slack", "post", `{"a":1}`))
	c := s.waitMCPCall(t, "c1")
	if c.GetError() != "" || c.GetIsError() || !strings.Contains(c.GetContentJson(), `posted {\"a\":1}`) {
		t.Fatalf("call = %+v", c)
	}
	if len(si.seen) != 1 || si.seen[0].ProjectID != uuidString(rig.project) || si.seen[0].Requester != "ada" {
		t.Fatalf("provider saw %+v", si.seen)
	}
	// The mail server still answers beside it.
	s.send(mcpListMsg("l2", HuddleMailServer))
	if l2 := s.waitMCPList(t, "l2"); l2.GetToolsJson() != huddleMailToolsJSON {
		t.Fatalf("mail list = %+v", l2)
	}
	if rig.client.callCount() != 0 || rig.servers.lookupCount() != 0 {
		t.Errorf("a built-in went to the remote client or the registry")
	}
}

// TestToolProviderNotEnabledIsRefused: a provider with no per-project switch
// on serves nothing, and a server not in the launch config is refused.
func TestToolProviderNotEnabledIsRefused(t *testing.T) {
	rig := newMCPRig(t)
	mail := newMailRig(t)
	si := &stubIntegration{}
	reg := integrations.NewRegistry()
	_ = reg.Register(si)
	_, s := rig.mailRun(t, mail, "huddle_slack")
	if err := rig.runner.builtins.addIntegrations(reg, nil, nil); err != nil {
		t.Fatal(err)
	}
	s.send(mcpCallMsg("c1", "huddle_slack", "post", `{}`))
	c := s.waitMCPCall(t, "c1")
	if !c.GetIsError() || !strings.Contains(c.GetContentJson(), "not enabled") || len(si.seen) != 0 {
		t.Fatalf("call = %+v, seen %d", c, len(si.seen))
	}
	s.send(mcpCallMsg("c2", "huddle_github", "x", `{}`))
	if c2 := s.waitMCPCall(t, "c2"); c2.GetErrorKind() != harnessv1.McpErrorKind_MCP_ERROR_KIND_NOT_CONFIGURED {
		t.Fatalf("unlisted built-in = %+v", c2)
	}
}

// TestLaunchNamesReachAProviderCall: from the launch's name list to a provider
// call, with no name injected by hand.
func TestLaunchNamesReachAProviderCall(t *testing.T) {
	rig := newMCPRig(t)
	mail := newMailRig(t)
	si := &stubIntegration{}
	reg := integrations.NewRegistry()
	if err := reg.Register(si); err != nil {
		t.Fatal(err)
	}
	on := func(_ context.Context, kind string, _ pgtype.UUID) (bool, error) {
		return kind == integrations.KindSlack, nil
	}
	launch := newBuiltinMCPRegistry()
	if err := launch.register(HuddleMailServer, mail.h.builtinMCP()); err != nil {
		t.Fatal(err)
	}
	if err := launch.addIntegrations(reg, nil, on); err != nil {
		t.Fatal(err)
	}
	base := func(context.Context, pgtype.UUID) ([]string, error) { return []string{"monarch"}, nil }
	names, err := launch.Names(base, nil)(context.Background(), rig.project)
	if err != nil || strings.Join(names, ",") != "monarch,huddle_mail,huddle_slack" {
		t.Fatalf("launch names = %v, %v", names, err)
	}
	_, s := rig.mailRun(t, mail, names...)
	if err := rig.runner.builtins.addIntegrations(reg, nil, on); err != nil {
		t.Fatal(err)
	}
	s.send(mcpCallMsg("c1", "huddle_slack", "post", `{}`))
	c := s.waitMCPCall(t, "c1")
	if c.GetError() != "" || c.GetIsError() || len(si.seen) != 1 {
		t.Fatalf("call = %+v, seen %d", c, len(si.seen))
	}
}

// TestLaunchNamesSkipAStoredBuiltinName: a legacy stored row named for a
// built-in is never listed by itself; the registry decides.
func TestLaunchNamesSkipAStoredBuiltinName(t *testing.T) {
	b := newBuiltinMCPRegistry()
	_ = b.register("huddle_slack", &stubBuiltin{on: false})
	base := func(context.Context, pgtype.UUID) ([]string, error) {
		return []string{"huddle_slack", "huddle_github", "monarch"}, nil
	}
	names, err := b.Names(base, nil)(context.Background(), pgtype.UUID{})
	if err != nil || strings.Join(names, ",") != "monarch" {
		t.Fatalf("names = %v, %v", names, err)
	}
}

// TestProviderRejectsAnUnknownTool: a name outside Tools() never reaches
// CallTool.
func TestProviderRejectsAnUnknownTool(t *testing.T) {
	si := &stubIntegration{}
	s := &providerMCPServer{p: si, enabled: func(context.Context, pgtype.UUID) (bool, error) { return true, nil }}
	res := s.Call(context.Background(), BuiltinMCPCall{Tool: "drop_everything", Args: `{}`})
	if !res.IsError || !strings.Contains(res.Text, "no tool") || len(si.seen) != 0 {
		t.Fatalf("res = %+v, seen %d", res, len(si.seen))
	}
}

func TestSetHuddleMailSecondCallIsAnError(t *testing.T) {
	rig := newMCPRig(t)
	mail := newMailRig(t)
	api := &SessionAPI{runner: rig.runner}
	if err := api.SetHuddleMail(nil); err != nil {
		t.Fatal(err)
	}
	if err := api.SetHuddleMail(mail.h); err != nil {
		t.Fatal(err)
	}
	if err := api.SetHuddleMail(mail.h); err == nil {
		t.Fatal("second SetHuddleMail succeeded")
	}
}

// TestAlwaysAllowRefusedForEveryBuiltin: no stored rule lets an agent call any
// built-in server's tool unasked.
func TestAlwaysAllowRefusedForEveryBuiltin(t *testing.T) {
	for _, n := range builtinMCPNames {
		if err := validateAlwaysAllow("mcp__"+n+"__tool", ""); err == nil || !strings.Contains(err.Error(), "always asks") {
			t.Errorf("%s: err = %v", n, err)
		}
	}
}

// TestReservedNamesAreRefusedAtEveryTier (IMM-3006): the create routes of the
// project, organization and install tiers refuse every reserved name, built-in
// or not, with a rule error (422), and the names in the Up section of
// migration 000104's name check are exactly that set, compared both ways, so
// the database and the API cannot drift apart.
func TestReservedNamesAreRefusedAtEveryTier(t *testing.T) {
	reserved := append([]string{mcpReservedName, mcpReservedGoalName}, builtinMCPNames...)
	body, err := os.ReadFile("../db/migrations/000104_email_integration_rows.sql")
	if err != nil {
		t.Fatal(err)
	}
	up, _, _ := strings.Cut(string(body), "-- +goose Down")
	m := regexp.MustCompile(`name <> ALL \(ARRAY\[([^\]]*)\]`).FindStringSubmatch(up)
	if m == nil {
		t.Fatal("the Up section has no name <> ALL (ARRAY[...]) check")
	}
	inCheck := map[string]bool{}
	for _, n := range regexp.MustCompile(`'([a-z_]+)'::text`).FindAllStringSubmatch(m[1], -1) {
		inCheck[n[1]] = true
	}
	inGo := map[string]bool{}
	for _, n := range reserved {
		inGo[n] = true
		if !inCheck[n] {
			t.Errorf("%q is reserved by the API and missing from migration 000104's check", n)
		}
	}
	for n := range inCheck {
		if !inGo[n] {
			t.Errorf("%q is in migration 000104's check but the API does not reserve it", n)
		}
	}
	for _, n := range reserved {
		for _, tier := range []string{MCPTierProject, MCPTierOrganization, MCPTierInstall} {
			var rule errMCPRule
			if err := validateMCPServerName(n, tier); !errors.As(err, &rule) || !strings.Contains(err.Error(), "reserved") {
				t.Errorf("validateMCPServerName(%q, %s) = %v, want a reserved rule error", n, tier, err)
			}
		}
	}
}
