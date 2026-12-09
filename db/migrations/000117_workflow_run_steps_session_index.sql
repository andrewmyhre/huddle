-- +goose Up

-- IMM-3173: the sessions lists find the run a step session belongs to by the
-- session id (one batched read per page), which the run's own (run_id, seq)
-- key cannot serve. Partial because a step has no session until it starts.
CREATE INDEX workflow_run_steps_session ON workflow_run_steps (session_id) WHERE session_id IS NOT NULL;

-- +goose Down
DROP INDEX workflow_run_steps_session;
