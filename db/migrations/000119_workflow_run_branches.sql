-- +goose Up

-- IMM-3165 (epic IMM-3162, ADR 0005 sections 5.2 and 5.5): parallel branches.
--
-- A run keeps one open execution per branch. branch is the branch an execution
-- ran in: '' is the root branch; a split at seq S opens S.0 to S.(N-1) inside
-- the branch it split, written as a '/'-separated path ("4.1/9.0"). A join's
-- execution is in the parent branch. step_kind is copied from the run's
-- snapshot so the run view needs no snapshot lookup; a join (and later a
-- sub-workflow or for-each) has no session. Every run stored before this is one
-- root branch of prompt steps, which is what the defaults say.
ALTER TABLE workflow_run_steps
    ADD COLUMN branch text NOT NULL DEFAULT '',
    ADD COLUMN step_kind text NOT NULL DEFAULT 'prompt',
    ADD CONSTRAINT workflow_run_steps_branch_check CHECK (char_length(branch) <= 500),
    ADD CONSTRAINT workflow_run_steps_step_kind_check CHECK (step_kind IN ('prompt', 'join', 'sub_workflow', 'for_each'));

-- +goose Down

ALTER TABLE workflow_run_steps
    DROP CONSTRAINT workflow_run_steps_step_kind_check,
    DROP CONSTRAINT workflow_run_steps_branch_check,
    DROP COLUMN step_kind,
    DROP COLUMN branch;
