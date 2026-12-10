-- +goose Up

-- IMM-3179 (epic IMM-3162, ADR 0005 section 4.7, D15): the approval gate. A step
-- of kind approval pauses its branch until a person answers.
--
-- The gate's message is the step's prompt (a template); show_outputs lists up to
-- 10 earlier outputs the person sees beside it (paths, picked, never typed);
-- output_fields declares the values the person may fill in. A prompt step has
-- no show_outputs. The kind-fields CHECK of 000118 is rewritten so an approval
-- step may hold a prompt and output fields, but never a skill, a profile or pod
-- limits (it runs no session).
ALTER TABLE workflow_steps
    ADD COLUMN show_outputs jsonb NOT NULL DEFAULT '[]',
    DROP CONSTRAINT workflow_steps_kind_check,
    DROP CONSTRAINT workflow_steps_kind_fields_check,
    DROP CONSTRAINT workflow_steps_output_fields_kind_check,
    ADD CONSTRAINT workflow_steps_kind_check CHECK (kind IN ('prompt', 'join', 'sub_workflow', 'for_each', 'approval')),
    ADD CONSTRAINT workflow_steps_kind_fields_check CHECK (
        (kind IN ('prompt', 'approval') OR prompt = '')
        AND (kind = 'prompt' OR (skill_name = '' AND profile_name = '' AND memory_limit IS NULL AND memory_request IS NULL AND cpu_limit IS NULL))
        AND (kind IN ('sub_workflow', 'for_each') OR (call_workflow_id IS NULL AND input_map = '{}'::jsonb))
        AND (kind = 'for_each' OR (list_path = '' AND concurrency = 1))
    ),
    ADD CONSTRAINT workflow_steps_output_fields_kind_check CHECK (kind IN ('prompt', 'approval') OR output_fields = '[]'::jsonb),
    ADD CONSTRAINT workflow_steps_show_outputs_check CHECK (jsonb_typeof(show_outputs) = 'array' AND jsonb_array_length(show_outputs) <= 10 AND pg_column_size(show_outputs) <= 65536),
    ADD CONSTRAINT workflow_steps_show_outputs_kind_check CHECK (kind = 'approval' OR show_outputs = '[]'::jsonb);

-- A waiting gate is an execution with status waiting and no session. request is
-- what the person sees, rendered when the gate was reached ({message, outputs});
-- answered_by and answered_at are who answered and when (the answer itself is
-- answer_id, answer and output as for any step).
ALTER TABLE workflow_run_steps
    ADD COLUMN request jsonb,
    ADD COLUMN answered_by text NOT NULL DEFAULT '',
    ADD COLUMN answered_at timestamp with time zone,
    DROP CONSTRAINT workflow_run_steps_status_check,
    DROP CONSTRAINT workflow_run_steps_step_kind_check,
    ADD CONSTRAINT workflow_run_steps_status_check CHECK (status IN ('pending', 'running', 'waiting', 'finished', 'failed', 'cancelled')),
    ADD CONSTRAINT workflow_run_steps_step_kind_check CHECK (step_kind IN ('prompt', 'join', 'sub_workflow', 'for_each', 'approval')),
    ADD CONSTRAINT workflow_run_steps_request_check CHECK (request IS NULL OR (jsonb_typeof(request) = 'object' AND pg_column_size(request) <= 65536));

-- A run is waiting while at least one of its gates waits. Open like pending and
-- running: the engine resumes it at boot and a cancel ends it.
ALTER TABLE workflow_runs
    DROP CONSTRAINT workflow_runs_status_check,
    ADD CONSTRAINT workflow_runs_status_check CHECK (status IN ('pending', 'running', 'waiting', 'finished', 'failed', 'cancelled'));
DROP INDEX workflow_runs_open;
CREATE INDEX workflow_runs_open ON workflow_runs (created_at) WHERE status IN ('pending', 'running', 'waiting');

-- A gate reached tells the person through the integration outbox.
ALTER TABLE integration_outbox
    DROP CONSTRAINT integration_outbox_kind_check,
    ADD CONSTRAINT integration_outbox_kind_check CHECK ((kind = ANY (ARRAY['session_finished'::text, 'session_failed'::text, 'approval_needed'::text, 'question_asked'::text, 'workflow_approval_needed'::text])));

-- +goose Down

DELETE FROM integration_outbox WHERE kind = 'workflow_approval_needed';
ALTER TABLE integration_outbox
    DROP CONSTRAINT integration_outbox_kind_check,
    ADD CONSTRAINT integration_outbox_kind_check CHECK ((kind = ANY (ARRAY['session_finished'::text, 'session_failed'::text, 'approval_needed'::text, 'question_asked'::text])));

DROP INDEX workflow_runs_open;
UPDATE workflow_runs SET status = 'running' WHERE status = 'waiting';
CREATE INDEX workflow_runs_open ON workflow_runs (created_at) WHERE status IN ('pending', 'running');
ALTER TABLE workflow_runs
    DROP CONSTRAINT workflow_runs_status_check,
    ADD CONSTRAINT workflow_runs_status_check CHECK (status IN ('pending', 'running', 'finished', 'failed', 'cancelled'));

-- Gates have no meaning without the engine that waits on them: remove them.
DELETE FROM workflow_run_steps WHERE step_kind = 'approval' OR status = 'waiting';
ALTER TABLE workflow_run_steps
    DROP CONSTRAINT workflow_run_steps_request_check,
    DROP CONSTRAINT workflow_run_steps_step_kind_check,
    DROP CONSTRAINT workflow_run_steps_status_check,
    ADD CONSTRAINT workflow_run_steps_step_kind_check CHECK (step_kind IN ('prompt', 'join', 'sub_workflow', 'for_each')),
    ADD CONSTRAINT workflow_run_steps_status_check CHECK (status IN ('pending', 'running', 'finished', 'failed', 'cancelled')),
    DROP COLUMN answered_at,
    DROP COLUMN answered_by,
    DROP COLUMN request;

DELETE FROM workflow_steps WHERE kind = 'approval';
ALTER TABLE workflow_steps
    DROP CONSTRAINT workflow_steps_show_outputs_kind_check,
    DROP CONSTRAINT workflow_steps_show_outputs_check,
    DROP CONSTRAINT workflow_steps_output_fields_kind_check,
    DROP CONSTRAINT workflow_steps_kind_fields_check,
    DROP CONSTRAINT workflow_steps_kind_check,
    ADD CONSTRAINT workflow_steps_kind_check CHECK (kind IN ('prompt', 'join', 'sub_workflow', 'for_each')),
    ADD CONSTRAINT workflow_steps_kind_fields_check CHECK (
        (kind = 'prompt' OR (prompt = '' AND skill_name = '' AND profile_name = '' AND memory_limit IS NULL AND memory_request IS NULL AND cpu_limit IS NULL))
        AND (kind IN ('sub_workflow', 'for_each') OR (call_workflow_id IS NULL AND input_map = '{}'::jsonb))
        AND (kind = 'for_each' OR (list_path = '' AND concurrency = 1))
    ),
    ADD CONSTRAINT workflow_steps_output_fields_kind_check CHECK (kind = 'prompt' OR output_fields = '[]'::jsonb),
    DROP COLUMN show_outputs;
