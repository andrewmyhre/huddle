-- +goose Up

-- IMM-3258: workflow sections. A section is a named, coloured band across the
-- editor's canvas that covers a contiguous run of a workflow's top-level steps,
-- such as "gather data" then "consolidate". Sections are annotation only: the
-- engine never reads them, routing ignores them and the run snapshot leaves
-- them out.
--
-- A section is stored as the step it starts at (first_step_id) plus a name and
-- a colour. It runs until the next section's first step in the top-level step
-- order (position), so a section has no end to store and the steps' order is
-- the sections' order. The steps above the first stored section are the
-- implicit default section, which has no row: a workflow with no rows is one
-- unnamed section. Renaming the default stores a row whose first step is the
-- workflow's first top-level step.
--
-- The colour is a name from the UI's fixed tone palette (the --tone-* tokens of
-- ui/src/app.css), so no hex value is stored.
--
-- One section per first step (the unique key, DEFERRABLE INITIALLY IMMEDIATE so
-- a replace that swaps two sections' first steps in one UPDATE does not clash
-- per row). The composite foreign key keeps the first step in the same
-- workflow ((id, workflow_id) is a key of workflow_steps since 000082).
--
-- What a CHECK cannot say, the routes hold under the workflow's row lock: at
-- most 50 sections per workflow, the first step is a top-level step (no
-- parent_step_id), and when a section's first step is deleted or moved into a
-- for-each's body, the section moves to the next top-level step by position,
-- or is dropped when there is none or that step already starts a section
-- (server/workflow_sections.go). ON DELETE CASCADE on the first step is only a
-- backstop for a writer that skips that rule: the section is dropped, never
-- left pointing at nothing.
CREATE TABLE workflow_sections (
    id uuid NOT NULL,
    workflow_id uuid NOT NULL,
    name text NOT NULL,
    color text NOT NULL,
    first_step_id uuid NOT NULL,
    created_at timestamp with time zone DEFAULT now() NOT NULL,
    updated_at timestamp with time zone DEFAULT now() NOT NULL,
    CONSTRAINT workflow_sections_pkey PRIMARY KEY (id),
    CONSTRAINT workflow_sections_workflow_fkey FOREIGN KEY (workflow_id) REFERENCES workflows(id) ON DELETE CASCADE,
    CONSTRAINT workflow_sections_first_step_fkey FOREIGN KEY (first_step_id, workflow_id) REFERENCES workflow_steps(id, workflow_id) ON DELETE CASCADE,
    CONSTRAINT workflow_sections_first_step_key UNIQUE (first_step_id) DEFERRABLE INITIALLY IMMEDIATE,
    CONSTRAINT workflow_sections_name_check CHECK (name = btrim(name) AND char_length(name) BETWEEN 1 AND 60),
    CONSTRAINT workflow_sections_color_check CHECK (color IN ('gray', 'blue', 'green', 'amber', 'red', 'orange', 'purple', 'teal', 'pink'))
);

CREATE INDEX workflow_sections_workflow ON workflow_sections (workflow_id);

-- +goose Down

DROP TABLE workflow_sections;
