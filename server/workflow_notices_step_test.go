package server

import (
	"context"
	"errors"
	"strings"
	"sync"
	"testing"

	"github.com/jackc/pgx/v5/pgtype"
	"go.uber.org/zap"

	"github.com/andrewmyhre/huddle/db/sqlc"
)

// stepNoticeRig drives the real NoticeStep with the session read, the
// provider secret and the notice store faked.
type stepNoticeRig struct {
	mu     sync.Mutex
	stored []SessionNotice
	runner *SessionStepRunner
}

func newStepNoticeRig(open func(context.Context, pgtype.UUID) (map[string]string, error)) *stepNoticeRig {
	r := &stepNoticeRig{}
	r.runner = &SessionStepRunner{
		api:            &SessionAPI{log: zap.NewNop(), runner: &sessionRunner{active: map[string]*sessionRun{}}, projectSecrets: open},
		providerSecret: func(context.Context, sqlc.Session) ([]byte, error) { return []byte("provider-secret-0123456789"), nil },
		getSession:     func(context.Context, pgtype.UUID) (sqlc.Session, error) { return sqlc.Session{}, nil },
		storeNotice: func(_ context.Context, _ sqlc.Session, n SessionNotice) {
			r.mu.Lock()
			defer r.mu.Unlock()
			r.stored = append(r.stored, n)
		},
	}
	return r
}

func TestWorkflowNoticesStepScrubsProviderAndProjectSecrets(t *testing.T) {
	rig := newStepNoticeRig(func(context.Context, pgtype.UUID) (map[string]string, error) {
		return map[string]string{"TOKEN": "project-secret-abcdefghij"}, nil
	})
	snap := WorkflowRunSnapshot{Name: "W"}
	step := &RunSnapshotStep{Name: "S"}
	both := "x provider-secret-0123456789 y project-secret-abcdefghij"
	rig.runner.NoticeStep(context.Background(), pgtype.UUID{}, stepAnsweredNotice(snap, step, both, nil))
	rig.runner.NoticeStep(context.Background(), pgtype.UUID{}, runFinishedNotice("W", RunFailed, "the engine could not continue: "+both, 1))
	if len(rig.stored) != 2 {
		t.Fatalf("stored %d notices, want 2", len(rig.stored))
	}
	for _, n := range rig.stored {
		all := n.Text + n.Workflow.Answer + n.Workflow.Reason
		if strings.Contains(all, "provider-secret") || strings.Contains(all, "project-secret") {
			t.Errorf("%s notice holds a secret: %+v", n.Code, n)
		}
	}
}

func TestWorkflowNoticesStepSecretsReadErrorStoresNothing(t *testing.T) {
	rig := newStepNoticeRig(func(context.Context, pgtype.UUID) (map[string]string, error) {
		return nil, errors.New("sealed store down")
	})
	rig.runner.NoticeStep(context.Background(), pgtype.UUID{}, runFinishedNotice("W", RunFailed, "boom", 1))
	if len(rig.stored) != 0 {
		t.Fatalf("stored %+v after a secrets read error", rig.stored)
	}
	rig = newStepNoticeRig(nil)
	rig.runner.providerSecret = func(context.Context, sqlc.Session) ([]byte, error) { return nil, errors.New("no provider") }
	rig.runner.NoticeStep(context.Background(), pgtype.UUID{}, runFinishedNotice("W", RunFailed, "boom", 1))
	if len(rig.stored) != 0 {
		t.Fatalf("stored %+v after a provider read error", rig.stored)
	}
}
