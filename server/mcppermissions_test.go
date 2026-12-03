package server

import (
	"net/http"
	"strings"
	"testing"

	"github.com/andrewmyhre/huddle/harness/state"
)

// MCP tool permissions (IMM-2678): the one prompt-free path for an MCP tool
// is a stored per-tool rule, mcp__<server>__<tool>.

func TestValidateAlwaysAllowMCPTool(t *testing.T) {
	t.Parallel()
	ok := []string{
		"mcp__monarch__list_accounts",
		"mcp__x__y",
		"mcp__a_1__tool__with__dunder", // `__` inside the tool part splits one way: the server name holds none
		"mcp__a__get-v2-beta",
		"mcp__" + strings.Repeat("a", maxMCPName) + "__" + strings.Repeat("t", 64),
	}
	for _, tool := range ok {
		if err := validateAlwaysAllow(tool, ""); err != nil {
			t.Errorf("%q refused: %v", tool, err)
		}
	}
	bad := map[string]string{
		"mcp__":                              "no server",
		"mcp__monarch":                       "whole server",
		"mcp__monarch__":                     "whole server, empty tool",
		"mcp__monarch__*":                    "wildcard tool",
		"mcp__*":                             "wildcard server",
		"mcp__*__list":                       "wildcard server with a tool",
		"mcp__mon*__list":                    "partial wildcard",
		"mcp__Monarch__list":                 "upper-case server",
		"mcp__huddle__dispatch_agent":        "reserved server",
		"mcp__x_y___z":                       "trailing underscore in the server name",
		"mcp__x___y":                         "tool starting with an underscore",
		"mcp____y":                           "empty server name",
		"mcp__x__y z":                        "space in the tool",
		"mcp__x__y/z":                        "slash in the tool",
		"mcp__x__y(1)":                       "parenthesis in the tool",
		"mcp__x__" + strings.Repeat("t", 65): "tool over 64 characters",
		"mcp__" + strings.Repeat("a", maxMCPName+1) + "__y": "server over 20 characters",
		"mcp__x__.y":     "tool starting with a dot",
		"mcp__x__get.v2": "a dot is rewritten to _ by the CLI, so it would collide with get_v2",
		"mcp__x__list_*": "wildcard at the tail",
		"mcp__x__a*b":    "wildcard in the middle",
		"mcp__x__*list":  "wildcard at the head",
	}
	for tool, why := range bad {
		if err := validateAlwaysAllow(tool, ""); err == nil {
			t.Errorf("%q accepted (%s)", tool, why)
		}
	}
	// A whole-server rule is refused for that reason, not for some other.
	for _, tool := range []string{"mcp__monarch", "mcp__monarch__"} {
		if err := validateAlwaysAllow(tool, ""); err == nil || !strings.Contains(err.Error(), "whole-server rule is not allowed") {
			t.Errorf("%q: error = %v, want the whole-server refusal", tool, err)
		}
	}
	// Content never goes with an MCP rule.
	for _, content := range []string{"a", "*", "domain:example.com"} {
		if err := validateAlwaysAllow("mcp__x__y", content); err == nil {
			t.Errorf("mcp__x__y with content %q accepted", content)
		}
	}
}

// A prompt for an MCP tool offers the exact tool: from the SDK's suggestion
// when it sent one, and built from the call when it sent none. A bad name is
// listed with its error and never offered.
func TestAlwaysAllowCandidatesOfAnMCPTool(t *testing.T) {
	t.Parallel()
	p := state.PermissionRequest{ToolName: "mcp__monarch__list_accounts", InputJSON: `{"a":1}`}
	opts := alwaysAllowOptions(p, nil)
	if len(opts) != 1 || opts[0].Rule != "mcp__monarch__list_accounts" || opts[0].ToolName != p.ToolName || opts[0].RuleContent != "" || opts[0].SuggestionID != "" {
		t.Fatalf("options with no suggestion = %+v, want the exact tool built from the call", opts)
	}
	p.Suggestions = []state.PermissionSuggestion{{ID: "s0", Allow: true, ToolName: p.ToolName}}
	opts = alwaysAllowOptions(p, nil)
	if len(opts) != 1 || opts[0].SuggestionID != "s0" || opts[0].Rule != p.ToolName {
		t.Fatalf("options with a suggestion = %+v, want s0", opts)
	}
	// A suggestion the SDK made as a wildcard is refused.
	p.Suggestions = []state.PermissionSuggestion{{ID: "s0", Allow: true, ToolName: "mcp__monarch__*"}}
	if opts = alwaysAllowOptions(p, nil); len(opts) != 1 || opts[0].SuggestionID != "" || opts[0].Rule != p.ToolName {
		t.Fatalf("options = %+v, want only the exact tool built from the call", opts)
	}
	bad := state.PermissionRequest{ToolName: "mcp__monarch__list accounts", InputJSON: `{}`}
	if opts = alwaysAllowOptions(bad, nil); len(opts) != 0 {
		t.Fatalf("options for a tool name the gate refuses = %+v, want none", opts)
	}
	if tool, _, ok := ruleFromCall("mcp__huddle__dispatch_agent", `{}`, false); ok {
		t.Fatalf("a rule was built for the reserved server's tool %q", tool)
	}
}

// End to end through the route: Always allow on an MCP prompt stores the
// exact-tool rule, and in Auto mode only that tool then runs without asking;
// another tool of the same server stays held, so does the same tool name on
// another server.
func TestAlwaysAllowOnAnMCPToolAllowsOnlyThatToolInAutoMode(t *testing.T) {
	t.Parallel()
	rig := newModeRig(t)
	rig.api.runner.mcp = &mcpProxy{servers: &fakeMCPServers{servers: map[string]MCPServerConfig{
		"monarch": {URL: "https://monarch.example/mcp", Enabled: true},
		"other":   {URL: "https://other.example/mcp", Enabled: false},
	}}, client: &fakeMCPClient{}}
	a := rig.create(t, "mcp mcp__monarch__list_accounts")
	req := rig.waitPending(t, a.ID)
	if len(req.AlwaysAllow) != 1 || req.AlwaysAllow[0].Rule != "mcp__monarch__list_accounts" {
		t.Fatalf("always_allow = %+v, want the exact MCP tool on offer", req.AlwaysAllow)
	}
	if res := rig.alwaysAllow(t, a.ID, req.RequestID, req.AlwaysAllow[0].SuggestionID); res.Code != http.StatusOK {
		t.Fatalf("always allow = %d: %s", res.Code, res.Body)
	}
	rules := rig.rules(t)
	if len(rules) != 1 || rules[0].ToolName != "mcp__monarch__list_accounts" || rules[0].RuleContent != "" {
		t.Fatalf("rules = %+v, want the one MCP rule", rules)
	}

	b := rig.create(t, "mcp mcp__monarch__list_accounts")
	if code, _ := rig.setMode(t, b.ID, PermissionModeAuto); code != http.StatusOK {
		t.Fatalf("set auto = %d", code)
	}
	if done, held := rig.settleRan(t, b.ID, 1); len(held) != 0 || done != 1 {
		t.Fatalf("the rule's tool: %d turns done, held %+v, want it to run unasked", done, held)
	}
	waitUntil(t, "the rule answer stored", func() bool { return len(rig.ruleAnswers(b.ID)) == 1 })
	if got := rig.ruleAnswers(b.ID)[0]; got != "PERMISSION_ANSWERER_RULE/mcp__monarch__list_accounts" {
		t.Fatalf("stored answer = %q, want RULE with the tool", got)
	}

	for _, other := range []string{"mcp__monarch__delete_account", "mcp__other__list_accounts"} {
		c := rig.create(t, "mcp "+other)
		if code, _ := rig.setMode(t, c.ID, PermissionModeAuto); code != http.StatusOK {
			t.Fatalf("set auto = %d", code)
		}
		held := rig.waitPending(t, c.ID)
		if held.ToolName != other {
			t.Fatalf("held = %q, want %q", held.ToolName, other)
		}
		if n := rig.api.runner.activeSession(c.ID).autoAllowPending(t.Context()); n != 0 {
			t.Fatalf("%s: Auto allowed %d, want the call held", other, n)
		}
		if got := pendingRequests(rig.get(t, c.ID)); len(got) != 1 {
			t.Fatalf("%s: pending = %+v, want it still held", other, got)
		}
	}
}

// A rule is stored only for a server the project has: pre-seeding one for a
// name nothing owns yet would let a server created later under that name run
// those tools unasked. A server that exists but is switched off still counts.
// With no proxy to ask, the answer is no.
func TestAlwaysAllowRefusesAnMCPServerTheProjectDoesNotHave(t *testing.T) {
	t.Parallel()
	rig := newModeRig(t)
	rig.api.runner.mcp = &mcpProxy{servers: &fakeMCPServers{servers: map[string]MCPServerConfig{
		"off": {URL: "https://off.example/mcp", Enabled: false},
	}}, client: &fakeMCPClient{}}

	g := rig.create(t, "mcp mcp__ghost__list")
	req := rig.waitPending(t, g.ID)
	res := rig.alwaysAllow(t, g.ID, req.RequestID, req.AlwaysAllow[0].SuggestionID)
	if res.Code != http.StatusUnprocessableEntity || !strings.Contains(res.Body, "no MCP server named ghost") {
		t.Fatalf("always allow for a server the project lacks = %d: %s", res.Code, res.Body)
	}
	if rules := rig.rules(t); len(rules) != 0 {
		t.Fatalf("rules = %+v, want none stored", rules)
	}
	if got := pendingRequests(rig.get(t, g.ID)); len(got) != 1 {
		t.Fatalf("pending = %+v, want the prompt still held after the refusal", got)
	}

	o := rig.create(t, "mcp mcp__off__list")
	req = rig.waitPending(t, o.ID)
	if res := rig.alwaysAllow(t, o.ID, req.RequestID, req.AlwaysAllow[0].SuggestionID); res.Code != http.StatusOK {
		t.Fatalf("always allow for a switched-off server = %d: %s", res.Code, res.Body)
	}

	rig.api.runner.mcp = nil
	n := rig.create(t, "mcp mcp__off__other")
	req = rig.waitPending(t, n.ID)
	if res := rig.alwaysAllow(t, n.ID, req.RequestID, req.AlwaysAllow[0].SuggestionID); res.Code != http.StatusUnprocessableEntity {
		t.Fatalf("always allow with no proxy = %d: %s, want it refused", res.Code, res.Body)
	}
}
