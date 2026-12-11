-- +goose Up

-- IMM-3193 (ADR 0005 section 4.3): a join step's fan-in rule. all_succeed is
-- the rule every join had before (wait for every branch of the split, fail if
-- any failed), so every existing step keeps it. all_finish waits for every
-- branch and carries on even when some failed. first releases as soon as one
-- branch reaches the join and cancels the branches still running. Only a join
-- may have another rule than all_succeed; the step route returns 422 for one on
-- another kind.
ALTER TABLE workflow_steps
    ADD COLUMN join_rule text NOT NULL DEFAULT 'all_succeed',
    ADD CONSTRAINT workflow_steps_join_rule_check CHECK (join_rule IN ('all_succeed', 'all_finish', 'first'));

-- +goose Down

ALTER TABLE workflow_steps
    DROP CONSTRAINT workflow_steps_join_rule_check,
    DROP COLUMN join_rule;
