package server

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5/pgtype"

	"github.com/andrewmyhre/huddle/db/sqlc"
)

// cleanRunInputs and cleanWorkflowInputs need no database (IMM-3034).
func TestCleanRunInputs(t *testing.T) {
	declared := []WorkflowDeclaredInput{{Name: "issue", Label: "Issue", Required: true}, {Name: "note", Label: "Note"}}
	if got, err := cleanRunInputs(declared, map[string]string{"issue": "IMM-1"}); err != nil || got["issue"] != "IMM-1" || len(got) != 1 {
		t.Errorf("required only: %v, %v", got, err)
	}
	if _, err := cleanRunInputs(declared, map[string]string{"issue": "1", "note": "n"}); err != nil {
		t.Errorf("both: %v", err)
	}
	for name, c := range map[string]struct {
		given map[string]string
		want  string
	}{
		"missing":        {nil, "issue"},
		"blank":          {map[string]string{"issue": " \t"}, "issue"},
		"only optional":  {map[string]string{"note": "n"}, "issue"},
		"unknown":        {map[string]string{"issue": "1", "x": "y"}, `"x"`},
		"NUL value":      {map[string]string{"issue": "\x00"}, "NUL"},
		"NUL key":        {map[string]string{"issue": "1", "n\x00": "y"}, "NUL"},
		"value too long": {map[string]string{"issue": strings.Repeat("é", maxWorkflowInputValue+1)}, "10000"},
	} {
		_, err := cleanRunInputs(declared, c.given)
		if err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s: %v, want an error naming %q", name, err, c.want)
		}
	}
	// A workflow that declares nothing takes nothing.
	if _, err := cleanRunInputs(nil, map[string]string{"a": "b"}); err == nil {
		t.Error("an undeclared input was accepted")
	}
	if got, err := cleanRunInputs(nil, nil); err != nil || got == nil || len(got) != 0 {
		t.Errorf("no inputs: %v, %v, want an empty map", got, err)
	}
	// 10000 characters exactly is fine.
	if _, err := cleanRunInputs(declared, map[string]string{"issue": strings.Repeat("é", maxWorkflowInputValue)}); err != nil {
		t.Errorf("the longest value: %v", err)
	}
}

func TestSnapshotWarningsBlockOnlyWhatStopsARun(t *testing.T) {
	a, b := "a0000000-0000-4000-8000-000000000001", "b0000000-0000-4000-8000-000000000002"
	step := func(id string) RunSnapshotStep { return RunSnapshotStep{ID: id, Name: "s" + id[:1]} }
	// b is unreachable (nothing links to it) and that does not block.
	snap := WorkflowRunSnapshot{Steps: []RunSnapshotStep{step(a), step(b)}}
	if all := snapshotWarnings(snap); len(all) != 1 || all[0].Kind != warnUnreachable || len(blockingWarnings(all)) != 0 {
		t.Errorf("unreachable step: %+v, want one unreachable and nothing blocking", all)
	}
	// a -> a with no other output: a loop with no way out.
	snap.Links = []RunSnapshotLink{{FromStepID: a, ToStepID: a}}
	if bl := blockingWarnings(snapshotWarnings(snap)); len(bl) != 1 || bl[0].Kind != warnNoExit || bl[0].StepID != a {
		t.Errorf("loop: %+v, want one no_exit on a", bl)
	}
	if bl := blockingWarnings(snapshotWarnings(WorkflowRunSnapshot{})); len(bl) != 1 || bl[0].Kind != warnNoSteps {
		t.Errorf("empty: %+v, want no_steps", bl)
	}
}

func TestWorkflowRunHandlersRefuseATokenAndNeedASession(t *testing.T) {
	api := NewWorkflowRunAPI(nil, nil)
	// A store that fails every call, so a handler that wrongly lets a request
	// through ends in a 500 the assertions see, not in a nil dereference.
	api.store = brokenRunStore{}
	// The token has a session too, so only the token check can refuse it.
	tok := noteRequestSession(context.WithValue(context.Background(), tokenKey{}, &Token{ID: "t1", Name: "bot", ProjectID: "p1"}), &Session{UserID: testSub})
	noSession := context.Background()
	p := "a0000000-0000-4000-8000-000000000001"
	calls := map[string]func(ctx context.Context) error{
		"list": func(ctx context.Context) error { _, err := api.List(ctx, &WorkflowRunsInput{ProjectID: p}); return err },
		"get": func(ctx context.Context) error {
			_, err := api.Get(ctx, &WorkflowRunInput{ProjectID: p, RunID: p})
			return err
		},
		"start": func(ctx context.Context) error {
			in := &StartWorkflowRunInput{ProjectID: p}
			in.Body.WorkflowID = p
			_, err := api.Start(ctx, in)
			return err
		},
		"cancel": func(ctx context.Context) error {
			_, err := api.Cancel(ctx, &WorkflowRunInput{ProjectID: p, RunID: p})
			return err
		},
	}
	for name, call := range calls {
		if err := call(tok); wrStatus(err) != http.StatusForbidden {
			t.Errorf("%s with a token: %v, want 403", name, err)
		}
		if name == "start" || name == "cancel" {
			if err := call(noSession); wrStatus(err) != http.StatusForbidden {
				t.Errorf("%s without a session: %v, want 403", name, err)
			}
		}
	}
}

// brokenRunStore is a workflowRunStore whose every call fails.
type brokenRunStore struct{ workflowRunStore }

func (brokenRunStore) GetProject(context.Context, pgtype.UUID) (sqlc.Project, error) {
	return sqlc.Project{}, errors.New("broken")
}

func wrStatus(err error) int {
	if err == nil {
		return http.StatusOK
	}
	var se interface{ GetStatus() int }
	if errors.As(err, &se) {
		return se.GetStatus()
	}
	return -1
}
