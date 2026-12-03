-- +goose Up

-- IMM-2030 (epic IMM-1997): the links between the steps of a workflow, the
-- third vertical. A link joins one OUTPUT of a step to the step that runs next.
--
-- An output is one of the step's declared answers (answer_id set) or its
-- implicit Any (answer_id NULL: Any is not stored as an answer, see 000081).
-- The target is a step of the same workflow (to_step_id set) or End (to_step_id
-- NULL). End is the implicit last step of every workflow, so it has no row.
--
-- Rules the table enforces, so a handler bug cannot break them:
--  - at most one link per output: one per (from step, answer), and one Any
--    link per from step (the two partial unique indexes: a plain unique
--    constraint treats NULLs as distinct and would allow two Any links);
--  - a link never crosses workflows: both ends carry the link's own
--    workflow_id through composite foreign keys;
--  - an answer link names an answer OF the from step (composite foreign key
--    on (answer_id, from_step_id)); an Any link skips that key because a
--    foreign key is not checked when one of its columns is NULL.
-- Deleting a step, or an answer, removes the links that name it, in either
-- direction (ON DELETE CASCADE): the output it left is then unlinked, and an
-- unlinked output ends the run (or follows Any). SET NULL was refused because it
-- would turn a deleted target into an explicit End silently.
--
-- Any may coexist with answer links: Any is the fall-through, taken when no
-- answer link applies to what the agent returned. An output with no link
-- ends the run. Unreachable steps and loops with no way out are warnings of
-- the graph check (server/workflow_graph.go), computed on read and not stored,
-- and they never block a write.
ALTER TABLE workflow_steps ADD CONSTRAINT workflow_steps_id_workflow_key UNIQUE (id, workflow_id);
ALTER TABLE workflow_step_answers ADD CONSTRAINT workflow_step_answers_id_step_key UNIQUE (id, step_id);

CREATE TABLE workflow_step_links (
    id uuid NOT NULL,
    workflow_id uuid NOT NULL,
    from_step_id uuid NOT NULL,
    answer_id uuid,
    to_step_id uuid,
    created_by text NOT NULL,
    created_at timestamp with time zone DEFAULT now() NOT NULL,
    CONSTRAINT workflow_step_links_pkey PRIMARY KEY (id),
    CONSTRAINT workflow_step_links_workflow_fkey FOREIGN KEY (workflow_id) REFERENCES workflows(id) ON DELETE CASCADE,
    CONSTRAINT workflow_step_links_from_fkey FOREIGN KEY (from_step_id, workflow_id) REFERENCES workflow_steps(id, workflow_id) ON DELETE CASCADE,
    CONSTRAINT workflow_step_links_to_fkey FOREIGN KEY (to_step_id, workflow_id) REFERENCES workflow_steps(id, workflow_id) ON DELETE CASCADE,
    CONSTRAINT workflow_step_links_answer_fkey FOREIGN KEY (answer_id, from_step_id) REFERENCES workflow_step_answers(id, step_id) ON DELETE CASCADE,
    CONSTRAINT workflow_step_links_created_by_check CHECK (created_by <> '')
);

CREATE UNIQUE INDEX workflow_step_links_answer ON workflow_step_links (from_step_id, answer_id) WHERE answer_id IS NOT NULL;
CREATE UNIQUE INDEX workflow_step_links_any ON workflow_step_links (from_step_id) WHERE answer_id IS NULL;
CREATE INDEX workflow_step_links_workflow ON workflow_step_links (workflow_id);
CREATE INDEX workflow_step_links_to ON workflow_step_links (to_step_id) WHERE to_step_id IS NOT NULL;

-- +goose Down

DROP TABLE workflow_step_links;
ALTER TABLE workflow_step_answers DROP CONSTRAINT workflow_step_answers_id_step_key;
ALTER TABLE workflow_steps DROP CONSTRAINT workflow_steps_id_workflow_key;
