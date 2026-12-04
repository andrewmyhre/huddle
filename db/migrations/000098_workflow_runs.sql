-- +goose Up

-- IMM-3034 (epic IMM-3032): workflow runs, schema only. Nothing here executes a
-- step: a run stays 'pending' until the engine (IMM-3035) picks it up.
--
-- Declared inputs (owner decision, IMM-3032): a workflow declares named inputs,
-- a list of {name, label, required, description}, that the person starting a
-- run fills in; step prompts use {{name}} placeholders. They are a jsonb array
-- on the workflow rather than a table: they are edited as a whole list with
-- the workflow, nothing references one by id, and a run keeps its own copy.
-- The handler validates each input; the CHECK keeps the shape and the cap.
ALTER TABLE workflows
    ADD COLUMN inputs jsonb NOT NULL DEFAULT '[]'::jsonb,
    ADD CONSTRAINT workflows_inputs_check CHECK (jsonb_typeof(inputs) = 'array' AND jsonb_array_length(inputs) <= 20);

-- The profile a step runs on (owner decision, IMM-3032), by name like
-- skill_name: resolved when the workflow runs through the project's profile
-- tiers, empty for the project default. No foreign key, for the reason
-- skill_name has none.
ALTER TABLE workflow_steps
    ADD COLUMN profile_name text NOT NULL DEFAULT '',
    ADD CONSTRAINT workflow_steps_profile_check CHECK (profile_name = '' OR (char_length(profile_name) <= 64 AND profile_name ~ '^[a-z0-9]+(-[a-z0-9]+)*$'));

-- A run of an organization's workflow in one project (a project runs its
-- organization's workflows). Everyone with Workflows: Read in the project sees
-- it (owner decision, IMM-3032), so the project is the scope of every query.
--
-- workflow_id is SET NULL when the workflow is deleted: a run is history and
-- outlives its workflow, which is why workflow_name is copied here. A project
-- deleted takes its runs with it.
--
-- snapshot is the workflow as it was when the run started: its name, inputs,
-- steps (with their answers) and links, as the engine will walk them. Later
-- edits of the workflow, or a deleted step, change nothing about a run that
-- has started, and the steps of a run name the snapshot's step ids (which is
-- why workflow_run_steps.step_id has no foreign key).
--
-- inputs is the object of name to value the person supplied, validated
-- against the snapshot's declared inputs.
--
-- status: pending (stored, not yet picked up by the engine), running,
-- finished, failed, cancelled. The last three are final and carry finished_at.
CREATE TABLE workflow_runs (
    id uuid NOT NULL,
    project_id uuid NOT NULL,
    workflow_id uuid,
    workflow_name text NOT NULL,
    status text NOT NULL DEFAULT 'pending',
    inputs jsonb NOT NULL DEFAULT '{}'::jsonb,
    snapshot jsonb NOT NULL,
    error text NOT NULL DEFAULT '',
    started_by text NOT NULL,
    cancelled_by text NOT NULL DEFAULT '',
    created_at timestamp with time zone DEFAULT now() NOT NULL,
    updated_at timestamp with time zone DEFAULT now() NOT NULL,
    finished_at timestamp with time zone,
    CONSTRAINT workflow_runs_pkey PRIMARY KEY (id),
    CONSTRAINT workflow_runs_project_fkey FOREIGN KEY (project_id) REFERENCES projects(id) ON DELETE CASCADE,
    CONSTRAINT workflow_runs_workflow_fkey FOREIGN KEY (workflow_id) REFERENCES workflows(id) ON DELETE SET NULL,
    CONSTRAINT workflow_runs_status_check CHECK (status IN ('pending', 'running', 'finished', 'failed', 'cancelled')),
    CONSTRAINT workflow_runs_inputs_check CHECK (jsonb_typeof(inputs) = 'object'),
    CONSTRAINT workflow_runs_snapshot_check CHECK (jsonb_typeof(snapshot) = 'object'),
    CONSTRAINT workflow_runs_final_check CHECK ((status IN ('finished', 'failed', 'cancelled')) = (finished_at IS NOT NULL)),
    CONSTRAINT workflow_runs_started_by_check CHECK (started_by <> '')
);

CREATE INDEX workflow_runs_project_created ON workflow_runs (project_id, created_at DESC, id);
CREATE INDEX workflow_runs_workflow ON workflow_runs (workflow_id) WHERE workflow_id IS NOT NULL;
-- The engine finds work by status.
CREATE INDEX workflow_runs_open ON workflow_runs (created_at) WHERE status IN ('pending', 'running');

-- One execution of one step of a run. A step may run more than once (a review
-- loop), so a run has a sequence of these: seq is 0-based and unique in the
-- run, in the order they ran.
--
-- step_id and step_name are the snapshot's, not foreign keys: the workflow's
-- step may have been deleted since. answer_id is the declared answer the agent
-- chose, answer its label, 'Any' when none matched (the label is reserved, so
-- it is unambiguous), '' until the step has answered. output is the
-- structured JSON the agent returned, which the next steps receive. session_id
-- is the step's own session (one session per step, owner decision); it has no
-- foreign key because every foreign key onto sessions must cascade (a deleted
-- session must not delete the record of the run), and a deleted session just
-- leaves the id dangling.
CREATE TABLE workflow_run_steps (
    id uuid NOT NULL,
    run_id uuid NOT NULL,
    seq integer NOT NULL,
    step_id uuid NOT NULL,
    step_name text NOT NULL,
    status text NOT NULL DEFAULT 'pending',
    answer_id uuid,
    answer text NOT NULL DEFAULT '',
    output jsonb,
    session_id uuid,
    error text NOT NULL DEFAULT '',
    created_at timestamp with time zone DEFAULT now() NOT NULL,
    started_at timestamp with time zone,
    finished_at timestamp with time zone,
    CONSTRAINT workflow_run_steps_pkey PRIMARY KEY (id),
    CONSTRAINT workflow_run_steps_run_fkey FOREIGN KEY (run_id) REFERENCES workflow_runs(id) ON DELETE CASCADE,
    CONSTRAINT workflow_run_steps_seq_key UNIQUE (run_id, seq),
    CONSTRAINT workflow_run_steps_seq_check CHECK (seq >= 0),
    -- The engine's cap on a step's structured output: 64 KiB, measured as
    -- pg_column_size of the value being written (before TOAST compresses it). The engine must refuse or
    -- truncate a larger output itself and fail the step with a readable error,
    -- because this CHECK would otherwise fail the write.
    CONSTRAINT workflow_run_steps_output_check CHECK (output IS NULL OR pg_column_size(output) <= 65536),
    CONSTRAINT workflow_run_steps_status_check CHECK (status IN ('pending', 'running', 'finished', 'failed', 'cancelled'))
);

-- +goose Down

DROP TABLE workflow_run_steps;
DROP TABLE workflow_runs;
ALTER TABLE workflow_steps DROP CONSTRAINT workflow_steps_profile_check, DROP COLUMN profile_name;
ALTER TABLE workflows DROP CONSTRAINT workflows_inputs_check, DROP COLUMN inputs;
