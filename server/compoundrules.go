package server

import (
	"encoding/json"
	"path/filepath"
	"regexp"
	"strings"

	"github.com/andrewmyhre/huddle/harness/state"
)

// Compound Bash commands by parts (IMM-2580, owner decision 2026-11-21,
// option A). A Bash command that joins simple commands with `&&`, `||`, `;`
// or a newline is allowed without a prompt when EVERY part is allowed by a
// stored Always allow rule, a part being allowed by the same single-command
// rule match as before. A `cd <path>` part is allowed with no rule when its
// target is inside the session's working directory.
//
// The harness is the only enforcer (harnesses/claude, bashAllowedByRules and
// bashParts.ts); this file is the server's twin, used to decide which rules
// a prompt offers (rulesForCompound) and checked against the harness by the
// shared table server/testdata/rule_gate.json (its "compound" cases).
//
// Deliberately NOT parsed: quotes. A command is cut at every literal
// separator, quoted or not, and each piece must pass the single-command
// match, which refuses `| & ; $ ( ) { } < > \` and a backtick anywhere. So a
// pipe, a substitution, a redirect, a subshell, a background `&` or an
// escape anywhere in the command means no part passes and the whole command
// is asked about. Cutting inside a quote can only make a part stricter than
// the shell's own view of it, never looser.

// compoundSplit cuts a command at the separators; `&&` and `||` are tried
// before the single characters they contain.
var compoundSplit = regexp.MustCompile(`&&|\|\||;|\r\n|\n|\r`)

// storedRule is one stored rule, as the matcher sees it.
type storedRule struct{ Tool, Content string }

// splitCompound is the command's non-empty, trimmed parts, nil when none.
func splitCompound(command string) []string {
	var out []string
	for _, p := range compoundSplit.Split(command, -1) {
		if p = strings.TrimSpace(p); p != "" {
			out = append(out, p)
		}
	}
	return out
}

// bashRuleMatches is the harness's ruleMatches for one Bash rule with
// content and one simple command.
func bashRuleMatches(content, command string) bool {
	command = strings.TrimSpace(command)
	if content == "" || command == "" || shellControl.MatchString(command) {
		return false
	}
	if validateAlwaysAllow("Bash", content) != nil {
		return false
	}
	if strings.HasSuffix(content, ":*") {
		prefix := strings.TrimSpace(strings.TrimSuffix(content, ":*"))
		return command == prefix || strings.HasPrefix(command, prefix+" ")
	}
	return command == strings.TrimSpace(content)
}

func partMatchesAny(rules []storedRule, part string) (storedRule, bool) {
	if startsWithAssignment(part) {
		return storedRule{}, false
	}
	for _, r := range rules {
		if r.Tool == "Bash" && bashRuleMatches(r.Content, part) {
			return r, true
		}
	}
	return storedRule{}, false
}

var cdPart = regexp.MustCompile(`^cd[ \t]+(\S+)$`)

// cdTargetText is the path a `cd` part names, when the part is a plain
// `cd <path>` the matcher can reason about: one word, no option, no home,
// glob, quote, variable or other shell syntax.
func cdTargetText(part string) (string, bool) {
	m := cdPart.FindStringSubmatch(part)
	if m == nil {
		return "", false
	}
	arg := m[1]
	if arg == "-" || strings.HasPrefix(arg, "-") || shellControl.MatchString(arg) || strings.ContainsAny(arg, "'\"~*?[]!#") {
		return "", false
	}
	if !cdDotsOK(arg) || !cdpathFree(arg) {
		return "", false
	}
	return arg, true
}

// cdpathFree reports whether the shell skips its CDPATH lookup for arg: an
// absolute path, or one whose first component is `.` or `..`. A bare name is
// looked up in CDPATH first, which the harness cannot know, so it is never
// judged.
func cdpathFree(arg string) bool {
	return strings.HasPrefix(arg, "/") || arg == "." || arg == ".." || strings.HasPrefix(arg, "./") || strings.HasPrefix(arg, "../")
}

// startsWithAssignment reports whether a part starts with a variable
// assignment (`PATH=/x ls`, `CDPATH=/ cd x`): it changes what the rest of
// the part does, so it is never matched by a rule and never offered one.
func startsWithAssignment(part string) bool {
	f := strings.Fields(part)
	return len(f) > 0 && strings.Contains(f[0], "=")
}

// cdDotsOK refuses a `..` anywhere but the start of a relative path. A `..`
// after a name is resolved by the shell through that name, which may be a
// symlink, and a lexical clean would then disagree with where the shell
// ends up.
func cdDotsOK(arg string) bool {
	leading := !strings.HasPrefix(arg, "/")
	for _, c := range strings.Split(arg, "/") {
		switch c {
		case "..":
			if !leading {
				return false
			}
		case "", ".":
		default:
			leading = false
		}
	}
	return true
}

// cdInside resolves a `cd` target against cur (a real, symlink-free path)
// and reports the real directory it reaches when that is the working
// directory or inside it. A target that does not exist, or whose real path
// leaves the working directory by `..` or by a symlink, is refused. A bare
// relative name is resolved from cur, with no CDPATH lookup (the harness's
// shell has none set).
func cdInside(workdir, cur, arg string) (string, bool) {
	if !filepath.IsAbs(arg) && cur == "" {
		return "", false
	}
	root, err := filepath.EvalSymlinks(workdir)
	if err != nil {
		return "", false
	}
	target := arg
	if !filepath.IsAbs(arg) {
		target = filepath.Join(cur, arg)
	}
	real, err := filepath.EvalSymlinks(filepath.Clean(target))
	if err != nil {
		return "", false
	}
	if real == root || strings.HasPrefix(real, strings.TrimSuffix(root, string(filepath.Separator))+string(filepath.Separator)) {
		return real, true
	}
	return "", false
}

// bashAllowedByRules reports whether every part of command is allowed, by
// one of rules or as a `cd` inside workdir, and the rules that allowed the
// non-cd parts. callCwd is the directory the shell is in for this call
// (the harness's hook reports it); a relative cd needs it. A command with no non-cd part is still allowed when every
// part is such a cd.
func bashAllowedByRules(rules []storedRule, command, workdir, callCwd string) ([]storedRule, bool) {
	parts := splitCompound(command)
	if len(parts) == 0 {
		return nil, false
	}
	var used []storedRule
	// The directory the shell is in for this call, when inside workdir: a
	// relative cd is judged only from it.
	cur := ""
	if workdir != "" && callCwd != "" {
		root, e1 := filepath.EvalSymlinks(workdir)
		call, e2 := filepath.EvalSymlinks(callCwd)
		if e1 == nil && e2 == nil && (call == root || strings.HasPrefix(call, strings.TrimSuffix(root, string(filepath.Separator))+string(filepath.Separator))) {
			cur = call
		}
	}
	for _, p := range parts {
		if arg, ok := cdTargetText(p); ok {
			if workdir == "" {
				return nil, false
			}
			next, inside := cdInside(workdir, cur, arg)
			if !inside {
				return nil, false
			}
			cur = next
			continue
		}
		r, ok := partMatchesAny(rules, p)
		if !ok {
			return nil, false
		}
		used = append(used, r)
	}
	return used, true
}

// prefixTools are the commands whose second word is a subcommand, so that
// `tool sub:*` is a sensible rule (IMM-2580 review). Any other command is
// offered as its exact command only: `sed e`, `tar xf`, `rm foo`, `curl url`
// or `ssh host` would otherwise be broad rules with a second word that is not
// a subcommand at all. Each tool lists the subcommands that push, delete, run
// code, read or write credentials or configuration, which are offered exact
// only too.
var prefixTools = map[string]map[string]bool{
	"git":     setOf("push", "config", "credential", "credential-store", "remote", "clean", "reset", "filter-branch", "filter-repo", "submodule", "rebase", "gc", "prune", "reflog", "worktree", "daemon", "hook", "bisect", "am", "apply", "restore", "checkout", "switch", "rm", "update-ref", "fast-import", "send-email", "archive", "bundle", "lfs"),
	"go":      setOf("run", "install", "get", "generate", "env", "mod", "work", "tool", "clean"),
	"npm":     setOf("exec", "x", "publish", "login", "logout", "adduser", "config", "token", "install", "i", "add", "ci", "link", "init", "create", "set-script", "unpublish", "deprecate", "owner", "access", "whoami", "start", "restart", "stop", "explore", "rebuild", "dist-tag", "team", "profile", "org", "pack", "uninstall", "remove", "rm", "update", "up", "audit"),
	"pnpm":    setOf("exec", "dlx", "x", "publish", "login", "logout", "config", "install", "i", "add", "link", "init", "create", "remove", "rm", "uninstall", "update", "up", "start", "env", "store", "setup", "deploy", "patch", "rebuild", "unlink", "import", "fetch", "audit"),
	"yarn":    setOf("exec", "dlx", "x", "publish", "login", "logout", "config", "install", "add", "link", "init", "create", "remove", "upgrade", "set", "start", "plugin", "npm", "unlink", "global", "cache"),
	"cargo":   setOf("run", "install", "publish", "login", "logout", "owner", "yank", "uninstall", "init", "new", "add", "remove", "fetch", "update", "clean", "bench", "xtask"),
	"make":    setOf(),
	"docker":  setOf("run", "exec", "cp", "rm", "rmi", "push", "login", "logout", "compose", "system", "volume", "network", "create", "commit", "load", "import", "kill", "build", "buildx", "context", "plugin", "secret", "swarm", "service", "stack", "config", "node", "trust", "tag", "save", "export", "attach", "start", "stop", "restart", "update", "prune", "container", "image"),
	"kubectl": setOf("delete", "exec", "cp", "apply", "create", "edit", "patch", "replace", "run", "attach", "debug", "port-forward", "proxy", "config", "drain", "cordon", "uncordon", "taint", "scale", "rollout", "set", "label", "annotate", "expose", "autoscale", "certificate", "auth", "label", "wait", "plugin", "kustomize", "diff"),
	"gh":      setOf("auth", "api", "secret", "ssh-key", "gpg-key", "extension", "alias", "config", "codespace", "gist", "repo", "release", "workflow", "run", "variable", "ruleset", "cache", "label", "org", "project", "browse", "attestation", "copilot", "pr", "issue"),
	"bun":     setOf("run", "x", "exec", "install", "i", "add", "remove", "rm", "link", "unlink", "update", "upgrade", "publish", "create", "init", "pm", "patch", "repl", "build", "test", "dev", "start"),
}

func setOf(w ...string) map[string]bool {
	m := map[string]bool{}
	for _, x := range w {
		m[x] = true
	}
	return m
}

// subcommandShape is what a second word must look like to be a subcommand:
// letters and hyphens, starting with a letter. No option, path, URL, host,
// version or file name.
var subcommandShape = regexp.MustCompile(`^[a-z][a-z-]*$`)

// scriptShape is a package script's name, for `npm run <script>`.
var scriptShape = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9:_-]*$`)

// rulesForPart is the rule Always allow offers for one part: `cmd sub:*`
// only for a prefixTools command with a plain, non-dangerous subcommand (so
// one answer covers every call of that subcommand), else the exact command;
// empty when neither may be stored. `npm run build` keeps its script name,
// since `npm run:*` would allow every script. The same choices as the
// single-command flow: an exact command, or an SDK suggestion.
func rulesForPart(part string) (prefix, exact string) {
	if shellControl.MatchString(part) || startsWithAssignment(part) {
		return "", ""
	}
	words := strings.Fields(part)
	if validateExactCommand(part) == nil {
		exact = part
	}
	if len(words) < 2 {
		return "", exact
	}
	danger, listed := prefixTools[words[0]]
	if !listed || !subcommandShape.MatchString(words[1]) || danger[words[1]] {
		// `npm run` is in the danger list so that `npm run:*` is never
		// built; the three-word form is handled below.
		if !(listed && (words[0] == "npm" || words[0] == "pnpm" || words[0] == "yarn" || words[0] == "bun") && words[1] == "run") {
			return "", exact
		}
	}
	n := 2
	if words[1] == "run" {
		if len(words) < 3 || !scriptShape.MatchString(words[2]) {
			return "", exact
		}
		n = 3
	}
	cand := strings.Join(words[:n], " ") + ":*"
	if validateAlwaysAllow("Bash", cand) == nil {
		prefix = cand
	}
	return prefix, exact
}

// compoundOffer is the rules Always allow lists for a compound Bash call:
// one per part that no stored rule allows yet and that is not a `cd`, in
// the call's order and without repeats. prefixes uses `cmd sub:*` where it
// can and exact the exact commands; ok is false for a command with fewer
// than two parts (the single-command path covers it), one with a part no
// rule can be stored for (a pipe, a substitution, a redirect...), or one
// with nothing left to store.
func compoundOffer(rules []storedRule, command string) (prefixes, exact []string, ok bool) {
	parts := splitCompound(command)
	if len(parts) < 2 {
		return nil, nil, false
	}
	seenP, seenE := map[string]bool{}, map[string]bool{}
	for _, p := range parts {
		if _, isCd := cdTargetText(p); isCd {
			continue
		}
		if _, matched := partMatchesAny(rules, p); matched {
			continue
		}
		pre, ex := rulesForPart(p)
		if ex == "" && pre == "" {
			return nil, nil, false
		}
		if pre == "" {
			pre = ex
		}
		if ex == "" {
			ex = pre
		}
		if !seenP[pre] {
			seenP[pre] = true
			prefixes = append(prefixes, pre)
		}
		if !seenE[ex] {
			seenE[ex] = true
			exact = append(exact, ex)
		}
	}
	return prefixes, exact, len(prefixes) > 0
}

// compoundCandidates are the Always allow options of a compound Bash call:
// one option storing a `cmd sub:*` rule per unmatched part and, when any
// part has a narrower exact form, a second storing the exact commands.
// nil when p is not a compound Bash call whose parts can all be stored.
func compoundCandidates(p *state.PermissionRequest, rules []storedRule) []alwaysAllowCandidate {
	if p.ToolName != "Bash" || p.InputTruncated {
		return nil
	}
	var in map[string]any
	if json.Unmarshal([]byte(p.InputJSON), &in) != nil {
		return nil
	}
	prefixes, exact, ok := compoundOffer(rules, asString(in["command"]))
	if !ok {
		return nil
	}
	mk := func(id string, contents []string) alwaysAllowCandidate {
		o := LabAlwaysAllowOption{SuggestionID: id, ToolName: "Bash"}
		var texts []string
		for _, c := range contents {
			t := ruleText("Bash", c)
			o.Rules = append(o.Rules, LabAlwaysAllowRule{ToolName: "Bash", RuleContent: c, Rule: t})
			texts = append(texts, t)
		}
		o.Rule = strings.Join(texts, ", ")
		var err error
		for _, c := range contents {
			if e := validateAlwaysAllow("Bash", c); e != nil {
				err = e
			}
		}
		return alwaysAllowCandidate{opt: o, err: err}
	}
	out := []alwaysAllowCandidate{mk(compoundOptionID, prefixes)}
	if strings.Join(prefixes, "\n") != strings.Join(exact, "\n") {
		out = append(out, mk(compoundExactOptionID, exact))
	}
	return out
}

// The ids of a compound call's options.
const (
	compoundOptionID      = "compound"
	compoundExactOptionID = "compound-exact"
)
