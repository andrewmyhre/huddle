-- +goose Up

-- IMM-3217 (ADR 0006 section 3.1, epic IMM-3215): a for-each step may hold an
-- inline body of ordinary steps. A body step names its for-each in
-- parent_step_id; null is top level. The composite foreign key keeps the parent
-- in the same workflow (the (id, workflow_id) key exists since 000082), and
-- ON DELETE CASCADE deletes a for-each's body with it, nested bodies included.
--
-- What a CHECK cannot say the step handler holds under the workflow's lock:
-- the parent is a for_each with no call_workflow_id, no step is its own
-- ancestor, a for_each with body steps cannot get a call_workflow_id, a link
-- joins two steps of one scope, and a group's members share a scope.
ALTER TABLE workflow_steps
    ADD COLUMN parent_step_id uuid,
    ADD CONSTRAINT workflow_steps_parent_fkey FOREIGN KEY (parent_step_id, workflow_id) REFERENCES workflow_steps(id, workflow_id) ON DELETE CASCADE,
    ADD CONSTRAINT workflow_steps_parent_not_self_check CHECK (parent_step_id IS DISTINCT FROM id);

CREATE INDEX workflow_steps_parent ON workflow_steps (parent_step_id) WHERE parent_step_id IS NOT NULL;

-- +goose Down

DROP INDEX workflow_steps_parent;
ALTER TABLE workflow_steps
    DROP CONSTRAINT workflow_steps_parent_not_self_check,
    DROP CONSTRAINT workflow_steps_parent_fkey,
    DROP COLUMN parent_step_id;
