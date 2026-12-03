-- +goose Up

-- IMM-2029 (epic IMM-1997): the steps of a workflow, the second vertical of
-- the Workflows epic. A step sends one prompt to an agent harness and returns
-- one of the answers it declares (docs/plan-high-level.md, "Workflow Step").
--
-- A step's answers are the short labels it may return, in their own table
-- (workflow_step_answers, below) so each has a stable id: links between steps
-- (IMM-2030) key on the answer id, and a rename must stay distinguishable from
-- a delete plus an add. The implicit "Any" output (the fall-through when no
-- declared answer is chosen) is NOT stored: every step has it, so storing it
-- would be a row that can disagree with the rule. The table refuses a label
-- named "Any" in any case.
--
-- skill_name is an optional reference to a skill BY NAME, empty for none. The
-- name is resolved when the workflow runs, against the running project's
-- skill tiers (project, then organization, then install), so there is no
-- foreign key: no project is in context while a workflow is edited, and the
-- skill may be one a project adds later.
--
-- position is the step's place in the list, 0-based and dense (a delete closes
-- the gap). The unique constraint is DEFERRABLE INITIALLY IMMEDIATE, so it is
-- checked at the end of each statement and not per row: a reorder renumbers
-- every step in one UPDATE without a transient clash. Links (IMM-2030) come
-- as their own table keyed to the step ids.
--
-- Step names are unique within a workflow ignoring case: a person picks a step
-- by name when linking.
CREATE TABLE workflow_steps (
    id uuid NOT NULL,
    workflow_id uuid NOT NULL,
    name text NOT NULL,
    prompt text NOT NULL DEFAULT '',
    skill_name text NOT NULL DEFAULT '',
    position integer NOT NULL,
    created_by text NOT NULL,
    updated_by text NOT NULL,
    created_at timestamp with time zone DEFAULT now() NOT NULL,
    updated_at timestamp with time zone DEFAULT now() NOT NULL,
    CONSTRAINT workflow_steps_pkey PRIMARY KEY (id),
    CONSTRAINT workflow_steps_workflow_fkey FOREIGN KEY (workflow_id) REFERENCES workflows(id) ON DELETE CASCADE,
    CONSTRAINT workflow_steps_position_key UNIQUE (workflow_id, position) DEFERRABLE INITIALLY IMMEDIATE,
    CONSTRAINT workflow_steps_name_check CHECK (name = btrim(name) AND char_length(name) BETWEEN 1 AND 100),
    CONSTRAINT workflow_steps_prompt_check CHECK (char_length(prompt) <= 20000),
    CONSTRAINT workflow_steps_skill_check CHECK (skill_name = '' OR (char_length(skill_name) <= 64 AND skill_name ~ '^[a-z0-9]+(-[a-z0-9]+)*$')),
    CONSTRAINT workflow_steps_position_check CHECK (position >= 0),
    CONSTRAINT workflow_steps_created_by_check CHECK (created_by <> ''),
    CONSTRAINT workflow_steps_updated_by_check CHECK (updated_by <> '')
);

CREATE UNIQUE INDEX workflow_steps_workflow_name ON workflow_steps (workflow_id, lower(name));

-- position is 0-based and dense per step, with the same deferred unique
-- constraint as the steps. A label is unique in its step ignoring case; that
-- index cannot be deferred, so a rename that swaps two labels parks them first
-- (the store does that). The 20-answer cap is the handler's: a CHECK cannot
-- count rows.
CREATE TABLE workflow_step_answers (
    id uuid NOT NULL,
    step_id uuid NOT NULL,
    label text NOT NULL,
    position integer NOT NULL,
    CONSTRAINT workflow_step_answers_pkey PRIMARY KEY (id),
    CONSTRAINT workflow_step_answers_step_fkey FOREIGN KEY (step_id) REFERENCES workflow_steps(id) ON DELETE CASCADE,
    CONSTRAINT workflow_step_answers_position_key UNIQUE (step_id, position) DEFERRABLE INITIALLY IMMEDIATE,
    CONSTRAINT workflow_step_answers_label_check CHECK (label = btrim(label) AND char_length(label) BETWEEN 1 AND 50 AND lower(label) <> 'any'),
    CONSTRAINT workflow_step_answers_position_check CHECK (position >= 0)
);

CREATE UNIQUE INDEX workflow_step_answers_step_label ON workflow_step_answers (step_id, lower(label));

-- +goose Down

DROP TABLE workflow_step_answers;
DROP TABLE workflow_steps;
