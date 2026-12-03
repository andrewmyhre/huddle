package server

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/andrewmyhre/huddle/harness/state"
)

type compoundGate struct {
	Tree struct {
		Dirs     []string          `json:"dirs"`
		Outside  string            `json:"outside"`
		Symlinks map[string]string `json:"symlinks"`
	} `json:"tree"`
	Compound []struct {
		Rules   []string `json:"rules"`
		Command string   `json:"command"`
		Allowed bool     `json:"allowed"`
		Note    string   `json:"note"`
	} `json:"compound"`
}

// gateTree builds the shared fixture's directory tree: a working directory
// with its sub-directories and symlinks, and a sibling directory outside it.
// The working directory is itself reached through a symlink, so the matcher
// is tested against a workdir that is not its own real path.
func gateTree(t *testing.T, g compoundGate) (work, out string) {
	t.Helper()
	real := t.TempDir()
	work = filepath.Join(real, "work")
	out = filepath.Join(real, g.Tree.Outside)
	for _, d := range g.Tree.Dirs {
		if err := os.MkdirAll(filepath.Join(work, d), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.MkdirAll(out, 0o755); err != nil {
		t.Fatal(err)
	}
	for name, target := range g.Tree.Symlinks {
		if err := os.Symlink(target, filepath.Join(work, name)); err != nil {
			t.Fatal(err)
		}
	}
	link := filepath.Join(real, "work-link")
	if err := os.Symlink(work, link); err != nil {
		t.Fatal(err)
	}
	return link, out
}

func loadCompoundGate(t *testing.T) compoundGate {
	t.Helper()
	b, err := os.ReadFile("testdata/rule_gate.json")
	if err != nil {
		t.Fatal(err)
	}
	var g compoundGate
	if err := json.Unmarshal(b, &g); err != nil {
		t.Fatal(err)
	}
	if len(g.Compound) < 80 {
		t.Fatalf("the gate file holds %d compound cases; the control is broken", len(g.Compound))
	}
	return g
}

func bashRules(contents []string) []storedRule {
	var out []storedRule
	for _, c := range contents {
		out = append(out, storedRule{Tool: "Bash", Content: c})
	}
	return out
}

// Every compound case of the shared table, against the server's matcher; the
// harness's runner.test.ts runs the same file against its own.
func TestCompoundGateAgreesWithTheTable(t *testing.T) {
	t.Parallel()
	g := loadCompoundGate(t)
	work, out := gateTree(t, g)
	allowed, refused := 0, 0
	for _, c := range g.Compound {
		cmd := strings.NewReplacer("{WORK}", work, "{OUT}", out).Replace(c.Command)
		_, ok := bashAllowedByRules(bashRules(c.Rules), cmd, work, work)
		if ok != c.Allowed {
			t.Errorf("%q (%s) with %v: allowed = %v, table says %v", c.Command, c.Note, c.Rules, ok, c.Allowed)
		}
		if c.Allowed {
			allowed++
		} else {
			refused++
		}
	}
	// The table must hold both answers in quantity, or a matcher that says
	// one thing always would pass.
	if allowed < 20 || refused < 40 {
		t.Fatalf("the table has %d allowed and %d refused cases", allowed, refused)
	}
}

func TestCompoundOfferIsForTheUnmatchedPartsOnly(t *testing.T) {
	t.Parallel()
	rules := bashRules([]string{"git status:*"})
	pre, ex, ok := compoundOffer(rules, "cd /w && git status && git diff HEAD~1 && go test ./... && git diff --stat")
	if !ok {
		t.Fatal("no offer")
	}
	if got := strings.Join(pre, "|"); got != "git diff:*|go test:*" {
		t.Errorf("prefixes = %q", got)
	}
	if got := strings.Join(ex, "|"); got != "git diff HEAD~1|go test ./...|git diff --stat" {
		t.Errorf("exact = %q", got)
	}
	for _, cmd := range []string{
		"git status && git diff | cat", // a pipe: nothing can be stored
		"git diff && echo $(whoami)",
		"git diff && git log > out",
		"git diff",               // not compound: the single path owns it
		"cd /w && git status",    // nothing left to store
		"git diff && bash -c ls", // a runner has no safe rule... exact refused? see below
		"git diff && (git log)",
	} {
		pre, ex, ok := compoundOffer(rules, cmd)
		if cmd == "git diff && bash -c ls" {
			// `bash -c ls` can be stored only as an exact rule, which is
			// allowed, so this one IS offered.
			if !ok || strings.Join(ex, "|") != "git diff|bash -c ls" || strings.Join(pre, "|") != "git diff:*|bash -c ls" {
				t.Errorf("%q: pre=%v ex=%v ok=%v", cmd, pre, ex, ok)
			}
			continue
		}
		if ok {
			t.Errorf("%q: offered %v / %v", cmd, pre, ex)
		}
	}
	// npm run keeps its script, npm exec is exact only.
	pre, _, _ = compoundOffer(nil, "npm run build && npm exec foo && npm test")
	if got := strings.Join(pre, "|"); got != "npm run build:*|npm exec foo|npm test:*" {
		t.Errorf("npm prefixes = %q", got)
	}
}

func compoundReq(cmd string) *state.PermissionRequest {
	b, _ := json.Marshal(map[string]string{"command": cmd})
	return &state.PermissionRequest{RequestID: "r", ToolName: "Bash", InputJSON: string(b)}
}

func TestCompoundCandidatesAreTheOnlyOptionsForACompoundCall(t *testing.T) {
	t.Parallel()
	p := compoundReq("cd /w && git status && git diff")
	// An SDK suggestion for one part would leave the call prompting again.
	p.Suggestions = []state.PermissionSuggestion{{ID: "s0", Allow: true, ToolName: "Bash", RuleContent: "git status:*"}}
	opts := alwaysAllowOptions(*p, nil)
	if len(opts) != 3 || opts[0].SuggestionID != compoundOptionID || opts[1].SuggestionID != compoundExactOptionID || opts[2].SuggestionID != wholeToolOptionID {
		t.Fatalf("options = %+v", opts)
	}
	if opts[0].Rule != "Bash(git status:*), Bash(git diff:*)" || len(opts[0].Rules) != 2 {
		t.Errorf("prefix option = %+v", opts[0])
	}
	if opts[1].Rule != "Bash(git status), Bash(git diff)" {
		t.Errorf("exact option = %+v", opts[1])
	}
	// Candidates validate every rule they carry.
	for _, c := range alwaysAllowCandidates(p, nil) {
		if c.err != nil {
			t.Errorf("%s: %v", c.opt.SuggestionID, c.err)
		}
	}
	// One option when exact and prefix are the same rule.
	if opts := alwaysAllowOptions(*compoundReq("npm test && ls"), nil); len(opts) != 3 {
		t.Errorf("npm test && ls: %+v", opts)
	}
	if opts := alwaysAllowOptions(*compoundReq("ls && ls"), nil); len(opts) != 2 || opts[0].Rule != "Bash(ls)" || opts[1].SuggestionID != wholeToolOptionID {
		t.Errorf("ls && ls: %+v", opts)
	}
	// Not compound, or truncated: the old path.
	if opts := alwaysAllowOptions(*compoundReq("git status"), nil); len(opts) != 2 || opts[0].SuggestionID != "" || opts[1].SuggestionID != wholeToolOptionID {
		t.Errorf("single: %+v", opts)
	}
	tr := compoundReq("git status && git diff")
	tr.InputTruncated = true
	if opts := alwaysAllowOptions(*tr, nil); len(opts) != 1 || opts[0].SuggestionID != wholeToolOptionID {
		t.Errorf("truncated: %+v", opts)
	}
	// A pipe anywhere: nothing is offered, as before.
	if opts := alwaysAllowOptions(*compoundReq("git status && git diff | cat"), nil); len(opts) != 1 || opts[0].SuggestionID != wholeToolOptionID {
		t.Errorf("pipe: %+v", opts)
	}
}

// IMM-2580 done-when: a run of `cd <workdir> && git ...` calls prompts at
// most once per distinct subcommand. Each prompt stands for a person
// choosing Always allow on the first offered option, as the UI does.
func TestARunOfCdAndGitCallsPromptsOncePerSubcommand(t *testing.T) {
	t.Parallel()
	g := loadCompoundGate(t)
	work, _ := gateTree(t, g)
	var calls []string
	for _, sub := range []string{"status", "diff", "log", "status", "diff --stat", "log -n 5", "status -s", "diff HEAD", "branch", "log --oneline", "branch -a", "status"} {
		calls = append(calls, "cd "+work+" && git "+sub)
	}
	// And the same calls with a second command joined on.
	for _, sub := range []string{"status", "diff", "log -3", "branch"} {
		calls = append(calls, "cd "+work+"/sub && git "+sub+" && git status")
	}
	var rules []storedRule
	prompts := 0
	for _, cmd := range calls {
		if _, ok := bashAllowedByRules(rules, cmd, work, work); ok {
			continue
		}
		prompts++
		opts := alwaysAllowOptions(*compoundReq(cmd), rules)
		if len(opts) == 0 {
			t.Fatalf("%q: prompted with no Always allow option", cmd)
		}
		for _, r := range opts[0].Rules {
			rules = append(rules, storedRule{Tool: r.ToolName, Content: r.RuleContent})
		}
		if _, ok := bashAllowedByRules(rules, cmd, work, work); !ok {
			t.Fatalf("%q still prompts after its rules were stored (%v)", cmd, rules)
		}
	}
	// status, diff, log and branch: four distinct subcommands.
	if prompts != 4 {
		t.Fatalf("prompts = %d, want 4 (one per distinct subcommand); rules = %v", prompts, rules)
	}
}

// IMM-2580 review: a prefix rule is built only for a known subcommand tool
// and a plain, non-dangerous subcommand. Everything else is the exact
// command, as in the single-command flow.
func TestCompoundNeverOffersABroadPrefix(t *testing.T) {
	t.Parallel()
	never := []string{
		"sed e", "sed e file", "tar xf a.tar", "rm foo", "curl https://evil.com", "ssh host", "mv a b", "chmod 777 f",
		"git push", "git push origin main", "git config user.name x", "git credential fill", "git remote add o u",
		"gh auth token", "gh api /user", "kubectl delete pod x", "kubectl exec x -- sh", "kubectl config view",
		"docker run alpine", "docker exec x sh", "go run .", "go install x", "go generate", "cargo run", "cargo install x",
		"npm exec foo", "npm publish", "npm install x", "npm run", "npm run -x", "pnpm dlx x", "yarn add x", "bun x y",
		"git -c alias.x=!id x", "git ./x", "git a/b", "git a:b", "git a.b", "git 1", "git Status", "go test/x",
		"cat file", "env x", "make -f x", "kubectl",
	}
	for _, part := range never {
		pre, ex := rulesForPart(part)
		if strings.HasSuffix(pre, ":*") {
			t.Errorf("%q: offered as prefix %q", part, pre)
		}
		// And so compoundOffer, which wraps it, offers the exact form.
		pres, exs, ok := compoundOffer(nil, "ls && "+part)
		if ok {
			for _, p := range pres {
				if p != "ls" && strings.HasSuffix(p, ":*") {
					t.Errorf("compoundOffer(%q) prefixes = %v", part, pres)
				}
			}
			if len(exs) != 2 || exs[1] != ex {
				t.Errorf("compoundOffer(%q) exact = %v, want ls and %q", part, exs, ex)
			}
		}
	}
	want := map[string]string{
		"git status": "git status:*", "git diff --stat": "git diff:*", "git log -n 5": "git log:*", "go test ./...": "go test:*",
		"npm test": "npm test:*", "npm run build": "npm run build:*", "pnpm run lint:fix": "pnpm run lint:fix:*", "cargo build": "cargo build:*",
		"kubectl get pods": "kubectl get:*", "gh status": "gh status:*", "docker ps": "docker ps:*", "make build": "make build:*",
	}
	for part, w := range want {
		if pre, _ := rulesForPart(part); pre != w {
			t.Errorf("%q: prefix = %q, want %q", part, pre, w)
		}
	}
}

// An assignment part is never matched and never offered a rule.
func TestCompoundRefusesAssignmentParts(t *testing.T) {
	t.Parallel()
	for _, part := range []string{"PATH=/x ls", "CDPATH=/ cd sub", "FOO=1 git status", "A=b"} {
		if pre, ex := rulesForPart(part); pre != "" || ex != "" {
			t.Errorf("%q: offered %q / %q", part, pre, ex)
		}
		if _, _, ok := compoundOffer(nil, "git status && "+part); ok {
			t.Errorf("compoundOffer offered a command with %q", part)
		}
		if _, ok := partMatchesAny([]storedRule{{Tool: "Bash", Content: part}}, part); ok {
			t.Errorf("%q matched its own exact rule", part)
		}
	}
}
