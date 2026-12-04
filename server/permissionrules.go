package server

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"time"

	"github.com/danielgtaylor/huma/v2"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"go.uber.org/zap"

	"github.com/andrewmyhre/huddle/db"
	"github.com/andrewmyhre/huddle/db/sqlc"
	harnessv1 "github.com/andrewmyhre/huddle/harness/gen/harnessv1"
	"github.com/andrewmyhre/huddle/harness/state"
)

// Always allow (IMM-2417). A person answering a permission prompt can allow
// the call and store a rule for the project, so later matching calls in any
// session of the project run without a prompt until someone deletes
// the rule. Rules are stored per project (project_permission_rules), in the
// SDK's own rule form (tool_name and rule_content, `Bash(npm test:*)`), and
// handed to the harness as a PermissionRules message after every Attached
// and whenever they change. The harness is the only matcher
// (harnesses/claude, ruleMatches): it fails closed, so a rule it cannot
// enforce never matches. What this file decides is which rules may be
// stored at all.

// A whole-tool rule (a tool name with no rule_content) allows every call to
// that tool. Owner decision, 2026-11-30 (IMM-2904), reversing the 2026-11-18
// one that limited it to Read, Grep and Glob: it is accepted for any tool,
// Bash, Write, Edit, WebFetch, WebSearch and a project MCP server's exact tool
// included. Personal MCP tools and Huddle Mail are still refused at every
// path (validateMCPToolRule). Pattern rules keep their own forms.

// builtinToolName is the form of a built-in tool's name in a rule. Anything
// else (`*`, `Bash(rm)`, a leading space) would show as an active rule and
// match nothing today, but could match if a matcher ever read parentheses or
// globs, so it is refused (IMM-2904 review).
var builtinToolName = regexp.MustCompile(`^[A-Za-z][A-Za-z0-9_]*$`)

// neverRuled are the tools no rule may name: the question tool, which a
// person answers, and the SDK sub-agent tools, which the harness decides itself
// (SDK_SUBAGENT_TOOLS and QUESTION_TOOL in harnesses/claude, which refuses the
// same names). A stored rule for one would be listed as active and do nothing.
var neverRuled = map[string]bool{"AskUserQuestion": true, "Agent": true, "Task": true, "ListAgents": true, "SendMessage": true}

// wholeToolOptionID is the suggestion id of the "every call to <tool>" option
// a permission prompt lists beside the narrower ones.
const wholeToolOptionID = "whole-tool"

// maxRuleContent is the longest rule_content the table takes.
const maxRuleContent = 2000

// shellControl matches the characters that make a Bash command more than
// one simple command or let it run another: separators, pipes,
// substitutions, redirections, grouping, escapes and newlines. A stored Bash
// rule holds none, as the harness's own matcher (SHELL_CONTROL) refuses them.
var shellControl = regexp.MustCompile("[;&|`$<>(){}\\\\\n\r]")

var domainRule = regexp.MustCompile(`(?i)^domain:[a-z0-9.-]+$`)

// errAlwaysAllow is why a rule cannot be stored; the answer is 422.
type errAlwaysAllow string

func (e errAlwaysAllow) Error() string { return string(e) }

// ruleText is a rule in the SDK's text form.
func ruleText(tool, content string) string {
	if content == "" {
		return tool
	}
	return tool + "(" + content + ")"
}

// validateAlwaysAllow reports why tool and content may not be stored as a
// project rule, or nil. It is the one gate both the options a prompt lists
// and the route that stores a rule go through.
func validateAlwaysAllow(tool, content string) error {
	switch {
	case strings.TrimSpace(tool) == "" || len(tool) > 200:
		return errAlwaysAllow("the rule names no tool")
	case len(content) > maxRuleContent:
		return errAlwaysAllow("the rule is too long")
	case strings.HasPrefix(tool, mcpToolPrefix):
		return validateMCPToolRule(tool, content)
	case !builtinToolName.MatchString(tool):
		return errAlwaysAllow("the rule's tool name must be a tool's own name (letters, digits and _, starting with a letter), with the pattern in the pattern field")
	case neverRuled[tool]:
		return errAlwaysAllow(fmt.Sprintf("a rule for %s is not allowed: a person answers it, or the harness decides it itself, so a rule could never apply", tool))
	case content == "":
		return nil
	case tool == "Bash":
		prefix := strings.HasSuffix(content, ":*")
		body := strings.TrimSuffix(content, ":*")
		if strings.TrimSpace(body) == "" || strings.Contains(body, "*") || shellControl.MatchString(body) {
			return errAlwaysAllow("a Bash rule must name one simple command, with no wildcard, pipe, separator, substitution or redirection")
		}
		// A prefix rule (`git status:*`) the harness enforces only when it
		// names a subcommand and does not start with a command runner, as
		// ruleMatchable in harnesses/claude decides; the same table is
		// checked against it in server/testdata/rule_gate.json.
		if prefix && runsOtherCommands(body) {
			return errAlwaysAllow("a Bash prefix rule may not start with a shell, interpreter or wrapper such as bash, sudo or env: it would allow every command")
		}
		if prefix && !namesSubcommand(body) {
			return errAlwaysAllow("a Bash prefix rule must name a command and a subcommand, such as `git status:*`: a bare `git:*` allows nearly everything")
		}
		return nil
	case tool == "WebFetch":
		if !domainRule.MatchString(content) {
			return errAlwaysAllow("a WebFetch rule must be domain:<host>")
		}
		return nil
	}
	return errAlwaysAllow(fmt.Sprintf("a rule for %s with content is not allowed: the harness cannot enforce it", tool))
}

// mcpToolPrefix starts every MCP tool's name (mcp__<server>__<tool>).
const mcpToolPrefix = "mcp__"

// mcpToolPart is the tool half of an MCP tool name a rule may name. The MCP
// spec allows 1 to 128 characters of letters, digits, `_`, `-` and `.`, but
// the Claude Code CLI rewrites every character outside [A-Za-z0-9_-] in an
// MCP name to `_` (the Agent SDK's sdk.d.ts says so for server names, and the
// model API's tool-name pattern is the same set, at most 64), so a remote tool
// `a.b` reaches the harness as `a_b`, colliding with a tool really named
// `a_b`. A `.` is therefore refused: a rule could not tell the two apart.
// The set is letters, digits, `_` and `-`, at most 64, and nothing else (so no
// `*`, space, quote or slash can make a rule that reads as a pattern),
// starting with a letter or digit so
// the rule's `__` after the server name is followed by a real name. `__`
// inside the tool part is fine: the server's name never holds `__` (the
// registry's rule), so the first `__` after `mcp__` always ends it and the
// split is one way.
var mcpToolPart = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_-]{0,63}$`)

// validateMCPToolRule is validateAlwaysAllow for an MCP tool (IMM-2678): the
// one stored form is the exact tool, `mcp__<server>__<tool>`, with no content.
// A wildcard or a whole-server rule (`mcp__name`, `mcp__name__`,
// `mcp__name__*`) is refused in v1: a server's tools can change under a rule
// and its read-only tools cannot be told from the rest (owner decision, epic
// IMM-2672: no prompt-free MCP tools beyond the ones a person named). Auto
// mode never allows an MCP tool (autoAllowPending), so a stored rule is the
// only prompt-free path, and the harness enforces it as a whole-tool rule
// (ruleMatches), only for a server this launch configured.
func validateMCPToolRule(tool, content string) error {
	if content != "" {
		return errAlwaysAllow("an MCP tool rule names the tool alone, with no content")
	}
	server, name, ok := strings.Cut(strings.TrimPrefix(tool, mcpToolPrefix), "__")
	if !ok || name == "" {
		return errAlwaysAllow("an MCP rule must name one tool, as mcp__<server>__<tool>: a whole-server rule is not allowed")
	}
	if strings.HasPrefix(server, mcpPersonalPrefix) {
		// IMM-2748: a project rule applies to every member's session, and a
		// personal tool acts as its owner's own accounts, so no rule is ever
		// stored for one, at any tier. A my_ server that predates the
		// reservation is refused too (it fails closed).
		return errAlwaysAllow("a personal tool always asks the owner: an always-allow rule cannot be stored for mcp__my_ tools")
	}
	if isBuiltinMCPName(server) {
		// Deliberate (IMM-2754): every send waits for a person, and no rule
		// is ever stored that lets an agent email without being asked.
		return errAlwaysAllow("Huddle Mail always asks: an always-allow rule cannot be stored for mcp__" + server + "__ tools")
	}
	if err := validateMCPName(server); err != nil {
		return errAlwaysAllow("the MCP rule's server name is not valid: " + err.Error())
	}
	if !mcpToolPart.MatchString(name) {
		return errAlwaysAllow("the MCP rule's tool name must be 1 to 64 letters, digits, `_` or `-`, starting with a letter or digit: a wildcard is not allowed")
	}
	return nil
}

// commandRunners are the commands that run another command or code from
// their arguments. A `prefix:*` rule starting with one would allow every
// command. The same list is in harnesses/claude (COMMAND_RUNNERS), and
// server/testdata/rule_gate.json holds it for both tests.
var commandRunners = map[string]bool{
	"bash": true, "sh": true, "zsh": true, "dash": true, "ksh": true, "fish": true, "env": true, "xargs": true,
	"python": true, "python2": true, "python3": true, "node": true, "nodejs": true, "deno": true, "bun": true,
	"perl": true, "ruby": true, "php": true, "lua": true, "eval": true, "exec": true, "source": true, ".": true,
	"sudo": true, "su": true, "doas": true, "nohup": true, "time": true, "timeout": true, "nice": true,
	"ionice": true, "command": true, "builtin": true, "setsid": true, "stdbuf": true, "chroot": true,
	"watch": true, "npx": true, "pnpx": true, "busybox": true, "find": true,
}

var pythonN = regexp.MustCompile(`^python\d`)

// runsOtherCommands is the harness's runsOtherCommands: the prefix's first
// word is a runner (on its basename), a variable assignment or a quoted
// word.
func runsOtherCommands(prefix string) bool {
	words := strings.Fields(prefix)
	first := ""
	if len(words) > 0 {
		first = words[0]
	}
	if strings.Contains(first, "=") || strings.ContainsAny(first, `'"`) {
		return true
	}
	base := strings.ToLower(first[strings.LastIndex(first, "/")+1:])
	return commandRunners[base] || pythonN.MatchString(base)
}

// namesSubcommand is the harness's namesSubcommand: at least two words, the
// second not an option.
func namesSubcommand(prefix string) bool {
	words := strings.Fields(prefix)
	return len(words) >= 2 && !strings.HasPrefix(words[1], "-")
}

// validateExactCommand is validateAlwaysAllow for a Bash rule built from a
// call, which is one exact command. A command that itself ends in `:*` is
// refused: stored, the harness would read it as the prefix rule without the
// `:*` and allow every command that starts with it.
func validateExactCommand(content string) error {
	if strings.HasSuffix(content, ":*") {
		return errAlwaysAllow("a command ending in :* cannot be stored as an exact-command rule: it would be read as a prefix rule")
	}
	return validateAlwaysAllow("Bash", content)
}

// LabAlwaysAllowOption is one rule Always allow can store for a prompt.
type LabAlwaysAllowOption struct {
	SuggestionID string               `json:"suggestion_id" doc:"The suggestion this rule is, to send to the always-allow route; empty for the rule built from the call."`
	ToolName     string               `json:"tool_name"`
	RuleContent  string               `json:"rule_content" doc:"Empty for a rule on the whole tool."`
	Rule         string               `json:"rule" doc:"The rule as it is stored and shown, such as Bash(npm test:*). For an option with several rules it is all of them, joined with \", \"."`
	Rules        []LabAlwaysAllowRule `json:"rules,omitempty" nullable:"false" doc:"Set only for a compound Bash call (IMM-2580), whose parts each need a rule: the rules the option stores, one per part no stored rule allows yet. Then tool_name is Bash and rule_content is empty, and choosing the option stores every rule in the list."`
}

// LabAlwaysAllowRule is one rule of a multi-rule Always allow option.
type LabAlwaysAllowRule struct {
	ToolName    string `json:"tool_name"`
	RuleContent string `json:"rule_content"`
	Rule        string `json:"rule" doc:"The rule as it is stored and shown, such as Bash(git status:*)."`
}

// alwaysAllowCandidate is a rule a prompt could store, with the reason it
// may not be when it may not.
type alwaysAllowCandidate struct {
	opt LabAlwaysAllowOption
	err error
}

// alwaysAllowCandidates are the rules for p: each allow suggestion that
// carries its rule in structured form, then, when none of those is
// storable, the rule built from the call. A candidate that fails
// validateAlwaysAllow is kept with its error, so the route can say why.
//
// A compound Bash call (IMM-2580: `cd dir && git status && git diff`) is
// offered rules for its parts instead: see compoundCandidates. A rule for one
// part alone would leave the call prompting again, so no single-part rule
// is listed beside them.
func alwaysAllowCandidates(p *state.PermissionRequest, rules []storedRule) []alwaysAllowCandidate {
	out := narrowCandidates(p, rules)
	// Every call to the tool (IMM-2904) is always on offer last, so the
	// narrower rule stays the first choice. That includes a compound Bash call,
	// whose own options are rules per part. A narrow candidate that already
	// is the whole-tool rule (Read, an MCP tool) is not listed twice.
	for _, c := range out {
		if c.opt.ToolName == p.ToolName && c.opt.RuleContent == "" && len(c.opt.Rules) == 0 {
			return out
		}
	}
	if p.ToolName != "" && validateAlwaysAllow(p.ToolName, "") == nil {
		out = append(out, alwaysAllowCandidate{opt: LabAlwaysAllowOption{
			SuggestionID: wholeToolOptionID, ToolName: p.ToolName, Rule: ruleText(p.ToolName, ""),
		}})
	}
	return out
}

func narrowCandidates(p *state.PermissionRequest, rules []storedRule) []alwaysAllowCandidate {
	if cs := compoundCandidates(p, rules); cs != nil {
		return cs
	}
	var out []alwaysAllowCandidate
	anyOK := false
	for _, sg := range p.Suggestions {
		if !sg.Allow || sg.ToolName == "" {
			continue
		}
		c := alwaysAllowCandidate{
			opt: LabAlwaysAllowOption{SuggestionID: sg.ID, ToolName: sg.ToolName, RuleContent: sg.RuleContent, Rule: ruleText(sg.ToolName, sg.RuleContent)},
			err: validateAlwaysAllow(sg.ToolName, sg.RuleContent),
		}
		anyOK = anyOK || c.err == nil
		out = append(out, c)
	}
	if anyOK {
		return out
	}
	if tool, content, ok := ruleFromCall(p.ToolName, p.InputJSON, p.InputTruncated); ok {
		out = append(out, alwaysAllowCandidate{
			opt: LabAlwaysAllowOption{ToolName: tool, RuleContent: content, Rule: ruleText(tool, content)},
			err: validateBuilt(tool, content),
		})
	}
	return out
}

// validateBuilt is the gate for a rule built from a call (ruleFromCall).
func validateBuilt(tool, content string) error {
	if tool == "Bash" {
		return validateExactCommand(content)
	}
	return validateAlwaysAllow(tool, content)
}

// pickCandidate is the candidate with this suggestion id (empty for the one
// built from the call), or nil.
func pickCandidate(cs []alwaysAllowCandidate, id string) *alwaysAllowCandidate {
	for i := range cs {
		if cs[i].opt.SuggestionID == id {
			return &cs[i]
		}
	}
	return nil
}

// alwaysAllowOptions are the candidates of p that may be stored.
func alwaysAllowOptions(p state.PermissionRequest, rules []storedRule) []LabAlwaysAllowOption {
	out := []LabAlwaysAllowOption{}
	for _, c := range alwaysAllowCandidates(&p, rules) {
		if c.err == nil {
			out = append(out, c.opt)
		}
	}
	return out
}

// ruleFromCall builds the rule for a call the SDK offered no suggestion
// for: for Bash the exact command, for WebFetch the host, for Read, Grep and
// Glob the tool alone (their whole-tool rule is the only sensible narrow one, so
// it is the built option rather than the later "whole-tool" one every other
// tool is offered, IMM-2904). ok is false for any other tool, and for a Bash or
// WebFetch input that was cut or unreadable, since a rule from half a
// command would be a different rule.
func ruleFromCall(tool, inputJSON string, truncated bool) (string, string, bool) {
	switch tool {
	case "Read", "Grep", "Glob":
		return tool, "", true
	}
	// An MCP tool is offered as the exact tool when it is a name the gate
	// takes (IMM-2678); its input does not matter.
	if strings.HasPrefix(tool, mcpToolPrefix) && validateMCPToolRule(tool, "") == nil {
		return tool, "", true
	}
	if truncated {
		return "", "", false
	}
	var in map[string]any
	if json.Unmarshal([]byte(inputJSON), &in) != nil {
		return "", "", false
	}
	switch tool {
	case "Bash":
		if cmd := strings.TrimSpace(asString(in["command"])); cmd != "" && !strings.HasSuffix(cmd, ":*") {
			return tool, cmd, true
		}
	case "WebFetch":
		raw, _ := in["url"].(string)
		if u, err := url.Parse(raw); err == nil && u.Hostname() != "" {
			return tool, "domain:" + strings.ToLower(u.Hostname()), true
		}
	}
	return "", "", false
}

func asString(v any) string {
	s, _ := v.(string)
	return s
}

// ProjectPermissionRule is a stored always-allow rule.
type ProjectPermissionRule struct {
	ID          string    `json:"id" format:"uuid"`
	ToolName    string    `json:"tool_name"`
	RuleContent string    `json:"rule_content" doc:"Empty for a rule on the whole tool."`
	Rule        string    `json:"rule" doc:"The rule in the SDK's form, such as Bash(npm test:*)."`
	Tier        string    `json:"tier" enum:"project,organization,install" doc:"Whose rule it is: the project's own, its organization's (every project of the organization inherits it) or the installation's (IMM-2906). A rule held at more than one tier is listed once, at the narrowest."`
	SwitchedOff bool      `json:"switched_off" doc:"The project switched this inherited rule off (PUT .../override). Always false for the project's own rules, and for a rule listed by an organization's or the install's own routes."`
	CreatedBy   string    `json:"created_by" doc:"The OIDC subject of the person who added it."`
	CreatedAt   time.Time `json:"created_at"`
}

func permissionRuleOut(r sqlc.ProjectPermissionRule) ProjectPermissionRule {
	return ProjectPermissionRule{ID: uuidString(r.ID), ToolName: r.ToolName, RuleContent: r.RuleContent,
		Rule: ruleText(r.ToolName, r.RuleContent), Tier: MCPTierProject, CreatedBy: r.CreatedBy, CreatedAt: r.CreatedAt.Time}
}

// ProjectPermissionRulesInput names a project's rules.
type ProjectPermissionRulesInput struct {
	ProjectID string `path:"projectID" doc:"The project's id or its slug."`
}

// ListProjectPermissionRulesOutput is the response of GET .../permission-rules.
type ListProjectPermissionRulesOutput struct {
	Body struct {
		Rules []ProjectPermissionRule `json:"rules" nullable:"false" doc:"Oldest first."`
	}
}

// DeleteProjectPermissionRuleInput names one rule of a project.
type DeleteProjectPermissionRuleInput struct {
	ProjectID string `path:"projectID" doc:"The project's id or its slug."`
	RuleID    string `path:"ruleID" format:"uuid" doc:"Rule id."`
}

// DeleteProjectPermissionRuleOutput is the response of DELETE .../permission-rules/{ruleID}.
type DeleteProjectPermissionRuleOutput struct {
	Body struct {
		StoppedSessions      []string `json:"stopped_sessions" nullable:"false" doc:"IMM-2662. The same list as stopped_conversations under its session name; the old key stays until the /conversations aliases go (IMM-2666)."`
		StoppedConversations []string `json:"stopped_conversations" nullable:"false" doc:"Running conversations of the project that were stopped because their harness could not be told the rule was deleted (the send was retried and failed). A stopped conversation never keeps allowing a deleted rule; send it a message to resume it with the current rules. Empty when every running conversation took the new list."`
	}
}

// ListPermissionRules is GET /api/v1/projects/{projectID}/permission-rules
// (IMM-2906): the project's EFFECTIVE list, its own rules and the ones it
// inherits from its organization and the installation, each with its tier and
// whether the project switched it off. Listing a rule here does not mean a
// session enforces it: sessions receive the project's own rules only until
// IMM-2907 (docs/sessions.md).
func (a *SessionAPI) ListPermissionRules(ctx context.Context, in *ProjectPermissionRulesInput) (*ListProjectPermissionRulesOutput, error) {
	id, err := a.ruleProject(ctx, in.ProjectID)
	if err != nil {
		return nil, err
	}
	rows, err := a.q.ListProjectPermissionRuleView(ctx, id)
	if err != nil {
		return nil, a.ruleStoreError(ctx, "list permission rules", err)
	}
	out := &ListProjectPermissionRulesOutput{}
	out.Body.Rules = make([]ProjectPermissionRule, 0, len(rows))
	for _, r := range rows {
		out.Body.Rules = append(out.Body.Rules, viewRuleOut(r))
	}
	return out, nil
}

// CreateProjectPermissionRuleInput is the request of POST .../permission-rules.
type CreateProjectPermissionRuleInput struct {
	ProjectID string `path:"projectID" doc:"The project's id or its slug."`
	Body      struct {
		ToolName    string `json:"tool_name" minLength:"1" maxLength:"200" doc:"The tool the rule is for, such as Bash, WebFetch or Read, or an MCP tool as mcp__<server>__<tool>."`
		RuleContent string `json:"rule_content,omitempty" maxLength:"2000" doc:"The pattern in the SDK's rule form, such as domain:www.amazon.com.au for WebFetch or npm test:* for Bash. Empty is a rule on the whole tool, which allows every call to it (any tool except personal and Huddle Mail MCP tools)."`
	}
}

// CreateProjectPermissionRuleOutput is the response of POST .../permission-rules.
type CreateProjectPermissionRuleOutput struct {
	Status int
	Body   struct {
		Rule                     ProjectPermissionRule `json:"rule" doc:"The rule stored. A rule the project already had is returned as it was."`
		UndeliveredConversations []string              `json:"undelivered_conversations" nullable:"false" doc:"Running conversations of the project that did not take the new list (the send was retried and failed). They keep asking about calls the rule covers until they reconnect or the rules change again."`
	}
}

// CreatePermissionRule is POST /api/v1/projects/{projectID}/permission-rules
// (IMM-2900): it stores a rule typed in by a person, without a prompt to
// answer, and gives every running session of the project the new list at
// once. The rule goes through the same gate as Always allow on a prompt
// (validateAlwaysAllow, so a Bash rule
// with shell control and a rule for a personal or Huddle Mail MCP tool are
// 422) and the same MCP server check. A rule the project already has is
// returned as it was.
func (a *SessionAPI) CreatePermissionRule(ctx context.Context, in *CreateProjectPermissionRuleInput) (*CreateProjectPermissionRuleOutput, error) {
	by, ok := actorFromContext(ctx)
	if !ok {
		return nil, huma.Error401Unauthorized("not signed in")
	}
	project, err := a.ruleProject(ctx, in.ProjectID)
	if err != nil {
		return nil, err
	}
	tool, content := strings.TrimSpace(in.Body.ToolName), in.Body.RuleContent
	if err := validateAlwaysAllow(tool, content); err != nil {
		return nil, huma.Error422UnprocessableEntity(err.Error())
	}
	if err := a.checkMCPRuleServer(ctx, project, tool); err != nil {
		return nil, err
	}
	id, err := newUUID()
	if err != nil {
		return nil, a.ruleStoreError(ctx, "mint permission rule id", err)
	}
	stored, err := a.q.AddProjectPermissionRule(ctx, sqlc.AddProjectPermissionRuleParams{
		ID: id, ProjectID: project, ToolName: tool, RuleContent: content, CreatedBy: by,
	})
	if err != nil {
		return nil, a.ruleStoreError(ctx, "store permission rule", err)
	}
	a.log.Info("permission rule added", zap.String("request_id", RequestIDFromContext(ctx)),
		zap.String("project", uuidString(project)), zap.String("rule", uuidString(stored.ID)), zap.String("by", by))
	delivery := a.runner.pushProjectRules(ctx, project, false)
	out := &CreateProjectPermissionRuleOutput{Status: http.StatusCreated}
	out.Body.Rule = permissionRuleOut(stored)
	out.Body.UndeliveredConversations = emptyIfNil(delivery.Undelivered)
	return out, nil
}

// DeletePermissionRule is DELETE .../permission-rules/{ruleID}: it removes
// the rule and tells every running session of the project at once, so
// the next call that rule allowed is asked about again. A session that
// cannot be told (after retries) is stopped and listed in the answer. A rule the project
// does not have, another project's included, is 404.
func (a *SessionAPI) DeletePermissionRule(ctx context.Context, in *DeleteProjectPermissionRuleInput) (*DeleteProjectPermissionRuleOutput, error) {
	by, ok := actorFromContext(ctx)
	if !ok {
		return nil, huma.Error401Unauthorized("not signed in")
	}
	project, err := a.ruleProject(ctx, in.ProjectID)
	if err != nil {
		return nil, err
	}
	var rid pgtype.UUID
	if err := rid.Scan(in.RuleID); err != nil || !rid.Valid {
		return nil, huma.Error404NotFound("no such permission rule")
	}
	n, err := a.q.DeleteProjectPermissionRule(ctx, sqlc.DeleteProjectPermissionRuleParams{ID: rid, ProjectID: project})
	if err != nil {
		return nil, a.ruleStoreError(ctx, "delete permission rule", err)
	}
	if n == 0 {
		return nil, huma.Error404NotFound("no such permission rule")
	}
	a.log.Info("permission rule deleted", zap.String("request_id", RequestIDFromContext(ctx)),
		zap.String("project", uuidString(project)), zap.String("rule", in.RuleID), zap.String("by", by))
	d := a.runner.pushProjectRules(ctx, project, true)
	out := &DeleteProjectPermissionRuleOutput{}
	out.Body.StoppedConversations = emptyIfNil(d.Stopped)
	out.Body.StoppedSessions = out.Body.StoppedConversations
	return out, nil
}

func emptyIfNil(s []string) []string {
	if s == nil {
		return []string{}
	}
	return s
}

func (a *SessionAPI) ruleProject(ctx context.Context, raw string) (pgtype.UUID, error) {
	id, err := parseProjectID(raw)
	if err != nil {
		return id, err
	}
	if _, err := a.q.GetProject(ctx, id); errors.Is(err, pgx.ErrNoRows) {
		return id, errNoSuchProject()
	} else if err != nil {
		return id, a.ruleStoreError(ctx, "read project", err)
	}
	return id, nil
}

func (a *SessionAPI) ruleStoreError(ctx context.Context, what string, err error) error {
	a.log.Warn(what+" failed", zap.String("request_id", RequestIDFromContext(ctx)), zap.Error(err))
	return huma.Error500InternalServerError("the permission rule store failed; try again")
}

// AlwaysAllowInput is the request of POST .../permissions/{requestID}/always-allow.
type AlwaysAllowInput struct {
	ProjectID string `path:"projectID" doc:"The project's id or its slug."`
	SessionID string `path:"conversationID" format:"uuid" doc:"Conversation id."`
	RequestID string `path:"requestID" minLength:"1" maxLength:"200" doc:"The request id, from the live view's permission_requests."`
	Body      struct {
		SuggestionID string `json:"suggestion_id,omitempty" maxLength:"200" doc:"The request's suggestion to store, by id, from its always_allow options. Empty stores the rule built from the call (the option whose suggestion_id is empty). No other rule can be sent: the rule is the server's, not the client's."`
	}
}

// AlwaysAllowOutput is the response of POST .../always-allow.
type AlwaysAllowOutput struct {
	Body struct {
		RequestID                string                  `json:"request_id"`
		Rule                     ProjectPermissionRule   `json:"rule" doc:"The rule stored. A rule the project already had is returned as it was. For a compound call's option (IMM-2580) the first of rules."`
		Rules                    []ProjectPermissionRule `json:"rules,omitempty" nullable:"false" doc:"Every rule stored, set only when the chosen option stored several (a compound Bash call)."`
		UndeliveredConversations []string                `json:"undelivered_conversations" nullable:"false" doc:"Running conversations of the project that did not take the new list (the send was retried and failed). They keep asking about calls the rule covers until they reconnect or the rules change again."`
	}
}

// AlwaysAllow is POST .../permissions/{requestID}/always-allow: it stores
// the chosen rule for the project, hands the project's rules to every
// running session of it, and allows this call. The rule is stored
// first, so if another answer lands between the pending check and the send
// the 409 still leaves the rule the person asked for. 422 when no such rule is on offer
// for the request or the rule may not be stored (a whole-tool rule for a
// tool that is not read-only); 409 when the session's harness cannot
// take project rules.
func (a *SessionAPI) AlwaysAllow(ctx context.Context, in *AlwaysAllowInput) (*AlwaysAllowOutput, error) {
	by, ok := actorFromContext(ctx)
	if !ok {
		return nil, huma.Error401Unauthorized("not signed in")
	}
	row, err := a.participantSession(ctx, in.ProjectID, in.SessionID)
	if err != nil {
		return nil, err
	}
	// The route's own permission is PermissionRules: Create. It also answers
	// a prompt, so the caller must hold PermissionPrompts: Answer too, which
	// docs/roles.md says and the plain answer route needs (a Contributor
	// holds both; a custom binding might hold only one).
	if !a.mayAnswerPrompts(ctx, by, row.ProjectID) {
		return nil, huma.Error403Forbidden("you do not have " + promptAnswerPermission.String() + ", which Always allow needs as well as " + rulesCreatePermission.String())
	}
	r := a.runner.activeSession(uuidString(row.ID))
	if r == nil {
		return nil, huma.Error409Conflict(errSessionEnded.Error())
	}
	view, ok := r.liveView()
	if !ok {
		return nil, huma.Error409Conflict(errPermissionNoHarness.Error())
	}
	if !view.Capabilities.PermissionRequests || !view.Capabilities.ProjectPermissionRules {
		return nil, huma.Error409Conflict("this conversation's harness does not take project permission rules, so Always allow is not available; Allow still works")
	}
	req := findPermissionRequest(view.Roots, in.RequestID)
	if req == nil {
		return nil, huma.Error409Conflict(errPermissionNotPending.Error())
	}
	if err := requirePersonalToolOwner(row, req, by); err != nil {
		return nil, err
	}
	held, err := a.q.ListProjectPermissionRules(ctx, row.ProjectID)
	if err != nil {
		return nil, a.ruleStoreError(ctx, "list permission rules", err)
	}
	chosen := pickCandidate(alwaysAllowCandidates(req, storedRulesOf(held)), in.Body.SuggestionID)
	switch {
	case chosen == nil:
		return nil, huma.Error422UnprocessableEntity("no such always-allow rule is on offer for this request")
	case chosen.err != nil:
		return nil, huma.Error422UnprocessableEntity(chosen.err.Error())
	}
	project := row.ProjectID
	toStore := chosen.opt.Rules
	if len(toStore) == 0 {
		toStore = []LabAlwaysAllowRule{{ToolName: chosen.opt.ToolName, RuleContent: chosen.opt.RuleContent}}
	}
	// A rule for an MCP tool is stored only for a server the project has
	// (IMM-2678): a rule for a name nothing owns yet would run the tools of
	// whatever server later takes that name, unasked.
	for _, r := range toStore {
		if err := a.checkMCPRuleServer(ctx, row.ProjectID, r.ToolName); err != nil {
			return nil, err
		}
	}
	var storedAll []sqlc.ProjectPermissionRule
	for _, r := range toStore {
		id, err := newUUID()
		if err != nil {
			return nil, a.ruleStoreError(ctx, "mint permission rule id", err)
		}
		stored, err := a.q.AddProjectPermissionRule(ctx, sqlc.AddProjectPermissionRuleParams{
			ID: id, ProjectID: project, ToolName: r.ToolName, RuleContent: r.RuleContent, CreatedBy: by,
		})
		if err != nil {
			return nil, a.ruleStoreError(ctx, "store permission rule", err)
		}
		storedAll = append(storedAll, stored)
		a.log.Info("permission rule added", zap.String("request_id", RequestIDFromContext(ctx)),
			zap.String("project", uuidString(project)), zap.String("rule", uuidString(stored.ID)), zap.String("by", by))
	}
	stored := storedAll[0]
	delivery := a.runner.pushProjectRules(ctx, project, false)
	d := &harnessv1.PermissionDecision{
		RequestId:  in.RequestID,
		Allow:      true,
		AnsweredBy: harnessv1.PermissionAnswerer_PERMISSION_ANSWERER_PERSON,
		Answerer:   by,
	}
	switch err := r.decidePermission(ctx, d); {
	case errors.Is(err, errPermissionNotPending), errors.Is(err, errPermissionsUnsupported), errors.Is(err, errPermissionNoHarness):
		return nil, huma.Error409Conflict(err.Error() + " (the rule was stored)")
	case err != nil:
		a.log.Warn("send permission decision failed", zap.String("request_id", RequestIDFromContext(ctx)), zap.Error(err))
		return nil, huma.Error503ServiceUnavailable("the decision was not delivered; the rule was stored and the request is still pending, try again")
	}
	out := &AlwaysAllowOutput{}
	out.Body.RequestID, out.Body.Rule = in.RequestID, permissionRuleOut(stored)
	if len(storedAll) > 1 {
		for _, r := range storedAll {
			out.Body.Rules = append(out.Body.Rules, permissionRuleOut(r))
		}
	}
	out.Body.UndeliveredConversations = emptyIfNil(delivery.Undelivered)
	return out, nil
}

var (
	promptAnswerPermission = Permission{Resource: PermissionPrompts, Verb: Answer}
	rulesCreatePermission  = Permission{Resource: PermissionRules, Verb: Create}
)

// mayAnswerPrompts reports whether sub holds PermissionPrompts: Answer in
// the project, by the same authorizer the guard uses. It fails closed: no
// authorizer, an unreadable project or an error is a no.
func (a *SessionAPI) mayAnswerPrompts(ctx context.Context, sub string, project pgtype.UUID) bool {
	return a.mayHold(ctx, sub, project, promptAnswerPermission)
}

// mayHold reports whether sub holds perm in the project, as mayAnswerPrompts
// does for its one permission and failing closed in the same cases.
func (a *SessionAPI) mayHold(ctx context.Context, sub string, project pgtype.UUID, perm Permission) bool {
	if a.activity.Authorizer == nil {
		return false
	}
	p, err := a.q.GetProject(ctx, project)
	if err != nil {
		return false
	}
	scope := db.Scope{Project: uuidString(project), Organization: organizationDomainOf(uuidString(p.OrganizationID))}
	ok, err := a.activity.Authorizer.Authorize(sub, scope, string(perm.Resource), string(perm.Verb))
	return err == nil && ok
}

// findPermissionRequest is the request with id among the nodes' pending
// ones, in the state package's form.
func findPermissionRequest(ns []*state.Node, id string) *state.PermissionRequest {
	for _, n := range ns {
		for i := range n.PermissionRequests {
			if n.PermissionRequests[i].RequestID == id {
				return &n.PermissionRequests[i]
			}
		}
		if p := findPermissionRequest(n.Children, id); p != nil {
			return p
		}
	}
	return nil
}

// permissionRulesSetter is a LabSession that takes the project's rules: the
// hub's Session.
type permissionRulesSetter interface {
	SetPermissionRules(ctx context.Context, rules []*harnessv1.PermissionRule) error
}

// liveView is the session's session view, false when it has none.
func (r *sessionRun) liveView() (state.View, bool) {
	r.mu.Lock()
	sess := r.session
	r.mu.Unlock()
	if sess == nil {
		return state.View{}, false
	}
	return sess.View(), true
}

// setPermissionRules gives the run's harness the whole list of the
// project's rules. A session that cannot take them, or none yet, is left as
// it is.
func (r *sessionRun) setPermissionRules(ctx context.Context, rules []*harnessv1.PermissionRule) error {
	r.mu.Lock()
	sess := r.session
	r.mu.Unlock()
	if s, ok := sess.(permissionRulesSetter); ok {
		return s.SetPermissionRules(ctx, rules)
	}
	return nil
}

// ruleRetries and ruleRetryWait are how often, and how long apart, a list
// of rules is sent to a harness before it is given up on. Vars so a test can
// shorten them.
var (
	ruleRetries   = 3
	ruleRetryWait = 50 * time.Millisecond
)

// sendRules sends rules to r, retrying a failure, and reports the last error.
func (r *sessionRun) sendRules(ctx context.Context, rules []*harnessv1.PermissionRule) error {
	var err error
	defer func() {
		if err == nil {
			r.rulesMu.Lock()
			r.heldRules = storedRulesOfWire(rules)
			r.rulesMu.Unlock()
		}
	}()
	for i := 0; i < ruleRetries; i++ {
		if i > 0 {
			select {
			case <-time.After(ruleRetryWait):
			case <-ctx.Done():
				return ctx.Err()
			}
		}
		if err = r.setPermissionRules(ctx, rules); err == nil {
			return nil
		}
		r.log.Warn("send project permission rules failed", zap.Int("attempt", i+1), zap.Error(err))
	}
	return err
}

// effectiveRulesWire is the wire form of a project's effective rules
// (IMM-2907): its own, its organization's and the install's, minus the ones
// it switched off, each carrying the tier it comes from. An inherited MCP
// tool rule (mcp__X__...) is kept only while the project's X is the server
// that tier's rule was made for: a project server named X shadows the
// organization's and the install's, and an organization server named X
// shadows the install's, so the wider tier's rule for X's tools must not
// allow the shadowing server's tools (IMM-2906 review). An organization rule
// for a server only the install has is kept, since the install's server is
// what the organization's admin saw when it was stored. Servers are looked up
// once per distinct name. With no way to look them up, an inherited MCP rule
// is dropped (fail closed); a project's own is not, as it always was.
func (c *sessionRunner) effectiveRulesWire(ctx context.Context, project pgtype.UUID) ([]*harnessv1.PermissionRule, error) {
	rows, err := c.store.ListEffectivePermissionRules(ctx, project)
	if err != nil {
		return nil, err
	}
	tiers := map[string]string{} // MCP server name -> tier of the project's server of that name, "" for none
	out := make([]*harnessv1.PermissionRule, 0, len(rows))
	for _, r := range rows {
		// A rule stored before IMM-2748 for a my_ server is never sent: the
		// personal server of that name shadows it, and its tools must ask.
		if isPersonalMCPTool(r.ToolName) {
			continue
		}
		if r.Tier != MCPTierProject {
			if rest, ok := strings.CutPrefix(r.ToolName, mcpToolPrefix); ok {
				name, _, _ := strings.Cut(rest, "__")
				tier, seen := tiers[name]
				if !seen {
					if c.mcp != nil && c.mcp.servers != nil {
						cfg, found, err := c.mcp.servers.MCPServer(ctx, uuidString(project), name)
						if err != nil {
							return nil, err
						}
						if found {
							tier = cfg.Tier
						}
					}
					tiers[name] = tier
				}
				if !inheritedRuleHoldsFor(r.Tier, tier) {
					continue
				}
			}
		}
		out = append(out, &harnessv1.PermissionRule{ToolName: r.ToolName, RuleContent: r.RuleContent, Tier: r.Tier})
	}
	return out, nil
}

// inheritedRuleHoldsFor reports whether a rule of ruleTier (organization or
// install) for an MCP server may still allow its tools when the project's
// server of that name is at serverTier ("" for none).
func inheritedRuleHoldsFor(ruleTier, serverTier string) bool {
	switch ruleTier {
	case MCPTierInstall:
		return serverTier == MCPTierInstall
	case MCPTierOrganization:
		return serverTier == MCPTierOrganization || serverTier == MCPTierInstall
	}
	return false
}

// RevokeRules gives a project's running sessions its current always-allow
// rules after some were deleted outside the rules routes (a deleted MCP
// server's, IMM-2678); a session whose harness cannot be told is stopped.
func (a *SessionAPI) RevokeRules(ctx context.Context, project pgtype.UUID) {
	a.runner.pushProjectRules(ctx, project, true)
}

// ProjectRulesChanged gives a project's running sessions their effective
// rules again (IMM-2907), after a switch-off or its removal. revoke is
// whether a rule stopped applying.
func (a *SessionAPI) ProjectRulesChanged(ctx context.Context, project pgtype.UUID, revoke bool) {
	a.runner.pushProjectRules(ctx, project, revoke)
}

// OrganizationRulesChanged is ProjectRulesChanged for every project of an
// organization (a rule added or deleted at that tier), and revoke is whether
// a rule went away.
func (a *SessionAPI) OrganizationRulesChanged(ctx context.Context, organization pgtype.UUID, revoke bool) {
	a.runner.pushOrganizationRules(ctx, organization, revoke)
}

// InstallRulesChanged is ProjectRulesChanged for every running session (a rule
// added or deleted at the install tier).
func (a *SessionAPI) InstallRulesChanged(ctx context.Context, revoke bool) {
	a.runner.pushRulesTo(ctx, a.runner.activeRuns(), revoke)
}

// ruleDelivery is what pushProjectRules could not do: the sessions it
// stopped because a deleted rule could not be taken away from their
// harness, and those a newly added rule did not reach (they get it when
// they reconnect or on the next change).
type ruleDelivery struct {
	Stopped     []string
	Undelivered []string
}

// pushProjectRules reads the project's rules and gives them to every
// running session of the project (IMM-2417). Reading and sending
// happen under one lock, so two changes close together cannot reach a
// harness in the wrong order. A failed send is retried; when it still
// fails, a revocation (revoke true, after a delete) must not leave a
// harness holding a rule that no longer exists, so that session is
// stopped (it can be resumed with a message, which relaunches the harness
// with the true list); after an add the session is left running and
// reported as undelivered, since missing a new rule only means more
// prompts. A read of the list that fails is treated the same way for every
// session of the project.
func (c *sessionRunner) pushProjectRules(ctx context.Context, project pgtype.UUID, revoke bool) ruleDelivery {
	return c.pushRulesTo(ctx, c.activeOfProject(uuidString(project)), revoke)
}

// pushOrganizationRules gives the effective rules to every running session
// of the organization's projects (IMM-2907). A project's organization is read
// once however many sessions it has; a project that cannot be read is treated
// like a list that cannot be read.
func (c *sessionRunner) pushOrganizationRules(ctx context.Context, organization pgtype.UUID, revoke bool) ruleDelivery {
	byProject := map[string]bool{} // project -> in the organization
	var runs []*sessionRun
	for _, r := range c.activeRuns() {
		in, seen := byProject[r.projectID]
		if !seen {
			var pid pgtype.UUID
			if err := pid.Scan(r.projectID); err == nil {
				if p, err := c.store.GetProject(ctx, pid); err == nil {
					in = p.OrganizationID == organization
				} else {
					c.log.Warn("read a project's organization failed", zap.String("project_id", r.projectID), zap.Error(err))
					in = true // cannot tell: it is told, and fails like a list that cannot be read
				}
			}
			byProject[r.projectID] = in
		}
		if in {
			runs = append(runs, r)
		}
	}
	return c.pushRulesTo(ctx, runs, revoke)
}

// pushRulesTo reads each project's effective rules once and gives them to
// every one of runs (IMM-2417, IMM-2907). Reading and sending happen under
// one lock, so two changes close together cannot reach a harness in the
// wrong order. A failed send is retried; when it still fails, a revocation
// (revoke true, after a delete) must not leave a harness holding a rule that
// no longer applies, so that session is stopped (it can be resumed with a
// message, which relaunches the harness with the true list); after an add the
// session is left running and reported as undelivered, since missing a new
// rule only means more prompts. A list that cannot be read is treated the
// same way for every session of that project.
func (c *sessionRunner) pushRulesTo(ctx context.Context, runs []*sessionRun, revoke bool) ruleDelivery {
	c.rulesMu.Lock()
	defer c.rulesMu.Unlock()
	var out ruleDelivery
	fail := func(r *sessionRun) {
		if revoke {
			r.log.Warn("stopping a session whose harness could not be told a rule was deleted")
			r.requestStop()
			out.Stopped = append(out.Stopped, r.idStr)
			return
		}
		out.Undelivered = append(out.Undelivered, r.idStr)
	}
	type listed struct {
		rules []*harnessv1.PermissionRule
		err   error
	}
	perProject := map[string]listed{}
	for _, r := range runs {
		l, ok := perProject[r.projectID]
		if !ok {
			var project pgtype.UUID
			if err := project.Scan(r.projectID); err != nil {
				l.err = err
			} else if l.rules, l.err = c.effectiveRulesWire(ctx, project); l.err != nil {
				c.log.Warn("read project permission rules failed", zap.String("project_id", r.projectID), zap.Error(l.err))
			}
			perProject[r.projectID] = l
		}
		if l.err != nil {
			fail(r)
			continue
		}
		if err := r.sendRules(ctx, l.rules); err != nil {
			fail(r)
		}
	}
	return out
}

// activeOfProject are the runs in flight in the project.
func (c *sessionRunner) activeOfProject(project string) []*sessionRun {
	c.mu.Lock()
	defer c.mu.Unlock()
	var out []*sessionRun
	for _, r := range c.active {
		if r.projectID == project {
			out = append(out, r)
		}
	}
	return out
}

// loadProjectRules gives a run that has just launched its project's
// effective rules (IMM-2907). A dispatched child is a session of its own
// project launched down the same path, so it gets the same list.
func (c *sessionRunner) loadProjectRules(ctx context.Context, r *sessionRun) {
	c.rulesMu.Lock()
	defer c.rulesMu.Unlock()
	var project pgtype.UUID
	if err := project.Scan(r.projectID); err != nil {
		return
	}
	rules, err := c.effectiveRulesWire(ctx, project)
	if err != nil {
		// No rules is the safe side: every call is asked about.
		r.log.Warn("read project permission rules failed", zap.Error(err))
		return
	}
	if err := r.sendRules(ctx, rules); err != nil {
		// A harness that cannot be told the rules runs with whatever it
		// has: none, at launch, so every call is asked about.
		r.log.Warn("give a launched session its project rules failed", zap.Error(err))
	}
}

// StopProject marks the project as being deleted (IMM-2446) and stops every
// session of the project that is in flight on this server, waiting
// until none is, or ctx ends. The mark makes launchSession refuse any
// launch in the project and makes a run still waiting in the provider's line
// or at the quota gate end instead of launching, so one pass is enough: a
// run either is in c.active when the pass reads it, waiting runs included
// (they hold no pod and end on the stop), or it was refused. A run another
// server drives is not reachable from here; the claims' removal does not
// wait for it (IMM-2425). The caller ends the mark with EndProjectDelete,
// whether or not this succeeded.
func (c *sessionRunner) StopProject(ctx context.Context, project string) error {
	c.mu.Lock()
	if c.deleting == nil {
		c.deleting = map[string]int{}
	}
	c.deleting[project]++
	c.mu.Unlock()
	runs := c.activeOfProject(project)
	for _, r := range runs {
		r.requestStop()
	}
	for _, r := range runs {
		select {
		case <-r.finished:
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	return nil
}

// maxDeletedProjects bounds the memory of finished deletes (see
// sessionRunner.deleted).
const maxDeletedProjects = 1024

// EndProjectDelete ends one StopProject's mark, when the delete ends. A
// delete that failed (deleted false) leaves the project launching again; one
// that finished keeps refusing launches in it for good (within the bound),
// since the project can never exist again.
func (c *sessionRunner) EndProjectDelete(project string, deleted bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.deleting[project] <= 1 {
		delete(c.deleting, project)
	} else {
		c.deleting[project]--
	}
	if !deleted {
		return
	}
	if c.deleted == nil {
		c.deleted = map[string]struct{}{}
	}
	if _, ok := c.deleted[project]; ok {
		return
	}
	c.deleted[project] = struct{}{}
	c.deletedOrder = append(c.deletedOrder, project)
	if len(c.deletedOrder) > maxDeletedProjects {
		delete(c.deleted, c.deletedOrder[0])
		c.deletedOrder = c.deletedOrder[1:]
	}
}

// projectDeletingLocked reports whether the project is being deleted or has
// been. c.mu must be held.
func (c *sessionRunner) projectDeletingLocked(project string) bool {
	if c.deleting[project] > 0 {
		return true
	}
	_, gone := c.deleted[project]
	return gone
}

// projectDeleting reports whether a delete of the project is under way or
// has finished.
func (c *sessionRunner) projectDeleting(project string) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.projectDeletingLocked(project)
}

func storedRulesOf(rows []sqlc.ProjectPermissionRule) []storedRule {
	out := make([]storedRule, 0, len(rows))
	for _, r := range rows {
		out = append(out, storedRule{Tool: r.ToolName, Content: r.RuleContent})
	}
	return out
}

func storedRulesOfWire(rules []*harnessv1.PermissionRule) []storedRule {
	out := make([]storedRule, 0, len(rules))
	for _, r := range rules {
		out = append(out, storedRule{Tool: r.GetToolName(), Content: r.GetRuleContent()})
	}
	return out
}

// projectRulesHeld are the project rules this run's harness last took,
// which a prompt's compound options are worked out against.
func (r *sessionRun) projectRulesHeld() []storedRule {
	r.rulesMu.Lock()
	defer r.rulesMu.Unlock()
	return r.heldRules
}

// checkMCPRuleServer is nil unless tool is an MCP tool of a server the
// project does not have, which is a 422. With no MCP proxy to ask, the answer
// is no: it fails closed.
func (a *SessionAPI) checkMCPRuleServer(ctx context.Context, project pgtype.UUID, tool string) error {
	rest, ok := strings.CutPrefix(tool, mcpToolPrefix)
	if !ok {
		return nil
	}
	name, _, _ := strings.Cut(rest, "__")
	p := a.runner.mcp
	if p == nil || p.servers == nil {
		return huma.Error422UnprocessableEntity("this server cannot check the MCP server the rule is for, so the rule is not stored")
	}
	_, found, err := p.servers.MCPServer(ctx, uuidString(project), name)
	if err != nil {
		a.log.Warn("check an MCP server for a rule failed", zap.String("request_id", RequestIDFromContext(ctx)), zap.Error(err))
		return huma.Error503ServiceUnavailable("the MCP server could not be checked, try again")
	}
	if !found {
		return huma.Error422UnprocessableEntity("the project has no MCP server named " + name + ", so a rule for its tools is not stored")
	}
	return nil
}
