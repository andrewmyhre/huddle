-- +goose Up

-- IMM-3170 (ADR 0005 section 4.4, epic IMM-3162): visual step groups. A group
-- is a labelled box on the graph editor's canvas around some of a workflow's
-- steps. It is visual only: the engine never reads it and the run snapshot
-- leaves it out.
--
-- No geometry is stored: the box is the bounding box of its members plus
-- padding, so it cannot disagree with the cards. Collapsed or expanded is a
-- view preference kept in the browser.
--
-- Membership is workflow_steps.group_id with a composite foreign key
-- (group_id, workflow_id), so a step cannot join another workflow's group.
-- Deleting a group clears group_id on its members (ON DELETE SET NULL
-- (group_id), PostgreSQL 15 and later, so workflow_id stays) and keeps the
-- steps. A step is in at most one group and groups do not nest.
CREATE TABLE workflow_step_groups (
    id uuid NOT NULL,
    workflow_id uuid NOT NULL,
    label text NOT NULL,
    color text NOT NULL DEFAULT 'gray',
    created_by text NOT NULL,
    updated_by text NOT NULL,
    created_at timestamp with time zone DEFAULT now() NOT NULL,
    updated_at timestamp with time zone DEFAULT now() NOT NULL,
    CONSTRAINT workflow_step_groups_pkey PRIMARY KEY (id),
    CONSTRAINT workflow_step_groups_workflow_fkey FOREIGN KEY (workflow_id) REFERENCES workflows(id) ON DELETE CASCADE,
    CONSTRAINT workflow_step_groups_id_workflow_key UNIQUE (id, workflow_id),
    CONSTRAINT workflow_step_groups_label_check CHECK (label = btrim(label) AND char_length(label) BETWEEN 1 AND 100 AND position(chr(0) in label) = 0),
    CONSTRAINT workflow_step_groups_color_check CHECK (color IN ('gray', 'blue', 'green', 'amber', 'red', 'purple', 'teal', 'pink')),
    CONSTRAINT workflow_step_groups_created_by_check CHECK (created_by <> ''),
    CONSTRAINT workflow_step_groups_updated_by_check CHECK (updated_by <> '')
);

CREATE INDEX workflow_step_groups_workflow ON workflow_step_groups (workflow_id, created_at, id);

ALTER TABLE workflow_steps
    ADD COLUMN group_id uuid,
    ADD CONSTRAINT workflow_steps_group_fkey FOREIGN KEY (group_id, workflow_id) REFERENCES workflow_step_groups(id, workflow_id) ON DELETE SET NULL (group_id);

CREATE INDEX workflow_steps_group ON workflow_steps (group_id) WHERE group_id IS NOT NULL;

-- +goose Down

ALTER TABLE workflow_steps DROP CONSTRAINT workflow_steps_group_fkey, DROP COLUMN group_id;
DROP TABLE workflow_step_groups;
