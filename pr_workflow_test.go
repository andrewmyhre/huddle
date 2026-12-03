package huddle

import (
	"os"
	"regexp"
	"slices"
	"strings"
	"testing"

	"go.yaml.in/yaml/v3"
)

// prWorkflow is the part of .github/workflows/pr.yml the security test reads.
type prWorkflow struct {
	On          map[string]any `yaml:"on"`
	Permissions map[string]any `yaml:"permissions"`
	Concurrency struct {
		Group            string `yaml:"group"`
		CancelInProgress bool   `yaml:"cancel-in-progress"`
	} `yaml:"concurrency"`
	Jobs map[string]struct {
		Name  string `yaml:"name"`
		If    string `yaml:"if"`
		Needs any    `yaml:"needs"`
		Perms any    `yaml:"permissions"`
		Steps []struct {
			Uses string         `yaml:"uses"`
			Run  string         `yaml:"run"`
			With map[string]any `yaml:"with"`
		} `yaml:"steps"`
	} `yaml:"jobs"`
}

const prWorkflowPath = ".github/workflows/pr.yml"

// prJobCondition is the gate every job carries: the private repo spends no
// Actions minutes until it is public, and a manual run still works.
const prJobCondition = "github.event.repository.private == false || github.event_name == 'workflow_dispatch'"

func loadPRWorkflow(t *testing.T) (prWorkflow, string) {
	t.Helper()
	data, err := os.ReadFile(prWorkflowPath)
	if err != nil {
		t.Fatalf("read %s: %v", prWorkflowPath, err)
	}
	var w prWorkflow
	if err := yaml.Unmarshal(data, &w); err != nil {
		t.Fatalf("parse %s: %v", prWorkflowPath, err)
	}
	return w, string(data)
}

// TestPRWorkflowSecurity pins the properties that make a fork pull request
// safe on GitHub Actions (IMM-2945, docs/ci-fork-prs.md): it triggers only on
// pull_request and workflow_dispatch, never pull_request_target; the token is
// read-only; no secret is referenced; every action is pinned to a full commit
// SHA; and every job is gated on the repo being public (or a manual run).
func TestPRWorkflowSecurity(t *testing.T) {
	w, raw := loadPRWorkflow(t)

	t.Run("triggers", func(t *testing.T) {
		var got []string
		for k := range w.On {
			got = append(got, k)
		}
		slices.Sort(got)
		if want := []string{"pull_request", "workflow_dispatch"}; !slices.Equal(got, want) {
			t.Errorf("triggers = %v, want exactly %v", got, want)
		}
		if strings.Contains(raw, "pull_request_target") {
			t.Errorf("pull_request_target appears in %s; it runs fork PRs with a write token and secrets", prWorkflowPath)
		}
	})

	t.Run("read-only token", func(t *testing.T) {
		if len(w.Permissions) != 1 || w.Permissions["contents"] != "read" {
			t.Errorf("top-level permissions = %v, want exactly {contents: read}", w.Permissions)
		}
		for name, j := range w.Jobs {
			if j.Perms != nil {
				t.Errorf("job %s sets its own permissions (%v); only the top-level read-only block may", name, j.Perms)
			}
		}
	})

	t.Run("no secrets", func(t *testing.T) {
		if regexp.MustCompile(`(?i)secrets\.`).MatchString(raw) {
			t.Errorf("%s references secrets.; a fork PR must run with none", prWorkflowPath)
		}
		if regexp.MustCompile(`(?i)\bsecrets:\s*inherit`).MatchString(raw) {
			t.Errorf("%s passes secrets: inherit", prWorkflowPath)
		}
	})

	t.Run("actions pinned to a commit SHA", func(t *testing.T) {
		pin := regexp.MustCompile(`^[A-Za-z0-9_.-]+/[A-Za-z0-9_./-]+@[0-9a-f]{40}$`)
		n := 0
		for name, j := range w.Jobs {
			for _, s := range j.Steps {
				if s.Uses == "" {
					continue
				}
				n++
				if !pin.MatchString(s.Uses) {
					t.Errorf("job %s: uses %q is not owner/repo@<40-hex commit SHA>", name, s.Uses)
				}
			}
		}
		if n == 0 {
			t.Errorf("no uses: found; the pin check ran over nothing")
		}
		// Every pinned use also carries a version comment, so a reviewer can
		// tell what the SHA is.
		for _, line := range strings.Split(raw, "\n") {
			if strings.Contains(line, "uses:") && !regexp.MustCompile(`@[0-9a-f]{40} # v\d`).MatchString(line) {
				t.Errorf("uses line without a version comment: %q", strings.TrimSpace(line))
			}
		}
	})

	t.Run("no expressions inside run blocks", func(t *testing.T) {
		for name, j := range w.Jobs {
			for _, s := range j.Steps {
				if strings.Contains(s.Run, "${{") {
					t.Errorf("job %s: run block contains ${{ (script injection); pass it through env: instead: %q", name, s.Run)
				}
			}
		}
	})

	t.Run("checkout does not persist credentials", func(t *testing.T) {
		n := 0
		for name, j := range w.Jobs {
			for _, s := range j.Steps {
				if !strings.HasPrefix(s.Uses, "actions/checkout@") {
					continue
				}
				n++
				if v, ok := s.With["persist-credentials"].(bool); !ok || v {
					t.Errorf("job %s: actions/checkout needs persist-credentials: false, got %v", name, s.With["persist-credentials"])
				}
			}
		}
		if n != len(w.Jobs) {
			t.Errorf("%d checkout steps for %d jobs; every job must check out with persist-credentials: false", n, len(w.Jobs))
		}
	})

	t.Run("every job gated on public or dispatch", func(t *testing.T) {
		if len(w.Jobs) == 0 {
			t.Fatalf("no jobs parsed")
		}
		for name, j := range w.Jobs {
			if strings.TrimSpace(j.If) != prJobCondition {
				t.Errorf("job %s: if = %q, want %q", name, j.If, prJobCondition)
			}
		}
	})

	t.Run("concurrency cancels superseded runs", func(t *testing.T) {
		if !w.Concurrency.CancelInProgress || !strings.Contains(w.Concurrency.Group, "github.event.pull_request.number") {
			t.Errorf("concurrency = %+v, want cancel-in-progress keyed on the PR number", w.Concurrency)
		}
	})
}

// TestPRWorkflowCoversWoodpeckerPRSteps checks that every Woodpecker
// pull_request step has an Actions job of the same name, and no job is
// extra, so removing the Woodpecker PR steps at publish loses no check
// (IMM-2945). The Woodpecker side is derived the way
// TestPullRequestStepsExposure derives it.
func TestPRWorkflowCoversWoodpeckerPRSteps(t *testing.T) {
	w, _ := loadPRWorkflow(t)
	data, err := os.ReadFile(".woodpecker.yml")
	if err != nil {
		t.Fatalf("read .woodpecker.yml: %v", err)
	}
	var doc struct {
		Steps []pipelineStep `yaml:"steps"`
	}
	if err := yaml.Unmarshal(data, &doc); err != nil {
		t.Fatalf("parse .woodpecker.yml: %v", err)
	}
	var want []string
	for _, s := range doc.Steps {
		onPR := len(s.When) == 0
		for _, c := range s.When {
			if c["event"] == "pull_request" {
				onPR = true
			}
		}
		if onPR {
			want = append(want, s.Name)
		}
	}
	if len(want) == 0 {
		t.Fatalf("no pull_request steps found in .woodpecker.yml")
	}
	var got []string
	for name, j := range w.Jobs {
		got = append(got, name)
		// The job name is what branch protection requires, so it must equal
		// the job id and the step name.
		if j.Name != name {
			t.Errorf("job %s has name %q; branch protection requires by name, keep them equal", name, j.Name)
		}
	}
	slices.Sort(want)
	slices.Sort(got)
	for _, n := range want {
		if !slices.Contains(got, n) {
			t.Errorf("Woodpecker pull_request step %s has no job in %s", n, prWorkflowPath)
		}
	}
	for _, n := range got {
		if !slices.Contains(want, n) {
			t.Errorf("job %s in %s has no Woodpecker pull_request step", n, prWorkflowPath)
		}
	}
	// Pin the literal list too, so a step dropped from both sides at once is
	// still noticed.
	lit := []string{"check-coding-image", "cline-scripts", "harness-claude", "lint", "sqlc-drift", "test", "test-db-1", "test-db-2", "test-race", "test-server-1", "test-server-2", "ui-check", "ui-test-1", "ui-test-2"}
	if !slices.Equal(got, lit) {
		t.Errorf("jobs = %v, want %v", got, lit)
	}
}

// TestPRWorkflowCommands pins that the Go test jobs still shard the way
// Woodpecker does and that the Go and Node versions come from the repo.
func TestPRWorkflowCommands(t *testing.T) {
	_, raw := loadPRWorkflow(t)
	for _, c := range []string{
		"sh scripts/ci-go-shard.sh ./db 1 2 -timeout 20m -parallel 8",
		"sh scripts/ci-go-shard.sh ./db 2 2 -timeout 20m -parallel 8",
		"sh scripts/ci-go-shard.sh ./server 1 2 -timeout 20m -parallel 8",
		"sh scripts/ci-go-shard.sh ./server 2 2 -timeout 20m -parallel 8",
		"go-version-file: go.mod",
		"node-version: 22.23.4",
		"pnpm run test --shard=1/2 --maxWorkers=2",
		"pnpm run test --shard=2/2 --maxWorkers=2",
		"push: false",
	} {
		if !strings.Contains(raw, c) {
			t.Errorf("%s no longer contains %q", prWorkflowPath, c)
		}
	}
}
