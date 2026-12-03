package server

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5/pgtype"
)

// The launch half of a project's agent instructions (IMM-2566): a create
// and every resume put the composed text in the harness's env.

// TestSessionLaunchGetsInstructions: a create launches with the
// composed text and a resume reads it again, so an edit applies from the
// next launch.
func TestSessionLaunchGetsInstructions(t *testing.T) {
	t.Parallel()
	rig := newConvAPIRig(t, nil)
	text := "first"
	calls := 0
	rig.api.WithInstructions(func(context.Context, pgtype.UUID, pgtype.UUID) (string, error) {
		calls++
		return text, nil
	})

	c := rig.create(t, "hi")
	rig.waitTurns(t, c.ID, 1)
	if s := rig.launcher.all(); len(s) != 1 || s[0].spec.Env[AgentInstructionsEnv] != "first" {
		t.Fatalf("create launched %d harnesses, env %q", len(s), rig.launcher.all()[0].spec.Env[AgentInstructionsEnv])
	}
	rig.endIdle(t, c.ID, 0)
	text = "second"
	if rec := rig.send(t, c.ID, "again"); rec.Code != http.StatusAccepted {
		t.Fatalf("resume = %d: %s", rec.Code, rec.Body)
	}
	rig.waitTurns(t, c.ID, 2)
	s := rig.launcher.all()
	if len(s) != 2 || s[1].spec.Env[AgentInstructionsEnv] != "second" {
		t.Fatalf("resume launched %d harnesses in all, env %q", len(s), s[len(s)-1].spec.Env[AgentInstructionsEnv])
	}
	if calls != 2 {
		t.Errorf("composed %d times, want once per launch (2)", calls)
	}
}

// TestSessionLaunchWithoutInstructionsStillGetsTheFixedLine: with no
// composer wired the agent is still told how to read the sender prefix.
func TestSessionLaunchWithoutInstructionsStillGetsTheFixedLine(t *testing.T) {
	t.Parallel()
	rig := newConvAPIRig(t, nil)
	c := rig.create(t, "hi")
	rig.waitTurns(t, c.ID, 1)
	got := rig.launcher.all()[0].spec.Env[AgentInstructionsEnv]
	if got != baseInstructions || !strings.Contains(got, "[From <name>]") {
		t.Errorf("env = %q", got)
	}
}

// TestSessionLaunchRefusedWhenInstructionsUnread: instructions that
// cannot be read refuse the create with 503, launching nothing.
func TestSessionLaunchRefusedWhenInstructionsUnread(t *testing.T) {
	t.Parallel()
	rig := newConvAPIRig(t, nil)
	rig.api.WithInstructions(func(context.Context, pgtype.UUID, pgtype.UUID) (string, error) { return "", errors.New("store down") })
	rec := rig.do(t, http.MethodPost, convPath(ConversationsPath, rig.project, ""), createBody(rig.provider, "claude-test", "hi"))
	if rec.Code != http.StatusServiceUnavailable || !strings.Contains(rec.Body.String(), "agent instructions") {
		t.Fatalf("create = %d: %s", rec.Code, rec.Body)
	}
	if n := len(rig.launcher.all()); n != 0 {
		t.Errorf("launched %d harnesses", n)
	}
}

// TestSessionLaunchPassesTheProjectsOrganization: the composer is given
// the project's own organization, so another organization's text cannot
// reach it.
func TestSessionLaunchPassesTheProjectsOrganization(t *testing.T) {
	t.Parallel()
	rig := newConvAPIRig(t, nil)
	// The rig's projects carry no organization; give this one its own.
	org, err := newUUID()
	if err != nil {
		t.Fatal(err)
	}
	pid, err := parseProjectID(rig.project)
	if err != nil {
		t.Fatal(err)
	}
	rig.db.mu.Lock()
	p := rig.db.projects[pid]
	p.OrganizationID = org
	rig.db.projects[pid] = p
	rig.db.mu.Unlock()
	var gotProject, gotOrg pgtype.UUID
	rig.api.WithInstructions(func(_ context.Context, project, org pgtype.UUID) (string, error) {
		gotProject, gotOrg = project, org
		return "x", nil
	})
	c := rig.create(t, "hi")
	rig.waitTurns(t, c.ID, 1)
	if gotProject != pid || gotOrg != org {
		t.Errorf("composer got project %v org %v, want %v and %v", gotProject, gotOrg, pid, org)
	}
}

// TestSessionLaunchRefusedWhenInstructionsTooLong: a pair over the
// combined cap refuses the create with a 409 that says so, launching nothing.
func TestSessionLaunchRefusedWhenInstructionsTooLong(t *testing.T) {
	t.Parallel()
	rig := newConvAPIRig(t, nil)
	rig.api.WithInstructions(func(context.Context, pgtype.UUID, pgtype.UUID) (string, error) {
		return "", errInstructionsCombined{org: 30000, project: 20000}
	})
	rec := rig.do(t, http.MethodPost, convPath(ConversationsPath, rig.project, ""), createBody(rig.provider, "claude-test", "hi"))
	if rec.Code != http.StatusConflict || !strings.Contains(rec.Body.String(), "together") || !strings.Contains(rec.Body.String(), "40960") {
		t.Fatalf("create = %d: %s", rec.Code, rec.Body)
	}
	if n := len(rig.launcher.all()); n != 0 {
		t.Errorf("launched %d harnesses", n)
	}
}
