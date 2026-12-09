-- +goose Up

-- IMM-3164 (epic IMM-3162, ADR 0005 sections 4.1 and 4.2): step kinds, and
-- parallel links.
--
-- A step has a kind. Every existing step is a prompt step and behaves as
-- before. join, sub_workflow and for_each are new; `approval` joins the CHECK
-- with IMM-3179. A sub_workflow or for_each step names the workflow it calls
-- (call_workflow_id) and maps the callee's inputs (input_map); a for_each also
-- has the list it runs over (list_path) and how many items run at once
-- (concurrency, 1 to 4, default 1).
--
-- Deleting the called workflow sets call_workflow_id to null instead of
-- blocking the delete; the graph check then reports missing_workflow and a run
-- cannot start. The called workflow being of the same organization is checked by
-- the step routes at save, not here.
--
-- The fields belong to kinds (workflow_steps_kind_fields_check), so a handler
-- bug cannot leave a join with a prompt or a prompt with a callee.
ALTER TABLE workflow_steps
    ADD COLUMN kind text NOT NULL DEFAULT 'prompt',
    ADD COLUMN call_workflow_id uuid REFERENCES workflows(id) ON DELETE SET NULL,
    ADD COLUMN input_map jsonb NOT NULL DEFAULT '{}',
    ADD COLUMN list_path text NOT NULL DEFAULT '',
    ADD COLUMN concurrency smallint NOT NULL DEFAULT 1,
    ADD CONSTRAINT workflow_steps_kind_check CHECK (kind IN ('prompt', 'join', 'sub_workflow', 'for_each')),
    ADD CONSTRAINT workflow_steps_input_map_check CHECK (jsonb_typeof(input_map) = 'object' AND pg_column_size(input_map) <= 65536),
    ADD CONSTRAINT workflow_steps_list_path_check CHECK (char_length(list_path) <= 500),
    ADD CONSTRAINT workflow_steps_concurrency_check CHECK (concurrency BETWEEN 1 AND 4),
    ADD CONSTRAINT workflow_steps_kind_fields_check CHECK (
        (kind = 'prompt' OR (prompt = '' AND skill_name = '' AND profile_name = '' AND memory_limit IS NULL AND memory_request IS NULL AND cpu_limit IS NULL))
        AND (kind IN ('sub_workflow', 'for_each') OR (call_workflow_id IS NULL AND input_map = '{}'::jsonb))
        AND (kind = 'for_each' OR (list_path = '' AND concurrency = 1))
    );

CREATE INDEX workflow_steps_call_workflow ON workflow_steps (call_workflow_id) WHERE call_workflow_id IS NOT NULL;

-- One output may now link to several steps (a parallel split). The two partial
-- unique indexes of 000082 (one link per output) become one unique index over
-- (from step, answer, target) with NULLS NOT DISTINCT: the same target twice
-- from one output is refused, and so is a second End link (a NULL target) from
-- one output, for an answer and for Any alike. The handler holds the rest:
-- at most 10 links per output, and an End link never beside step links.
DROP INDEX workflow_step_links_answer;
DROP INDEX workflow_step_links_any;
CREATE UNIQUE INDEX workflow_step_links_output_target ON workflow_step_links (from_step_id, answer_id, to_step_id) NULLS NOT DISTINCT;

-- +goose Down

-- The one-link-per-output indexes cannot hold a parallel split: keep the oldest
-- link of each output.
DROP INDEX workflow_step_links_output_target;
DELETE FROM workflow_step_links l
USING workflow_step_links k
WHERE l.from_step_id = k.from_step_id AND l.answer_id IS NOT DISTINCT FROM k.answer_id
  AND (l.created_at, l.id) > (k.created_at, k.id);
CREATE UNIQUE INDEX workflow_step_links_answer ON workflow_step_links (from_step_id, answer_id) WHERE answer_id IS NOT NULL;
CREATE UNIQUE INDEX workflow_step_links_any ON workflow_step_links (from_step_id) WHERE answer_id IS NULL;

-- Steps of the new kinds have no prompt-step meaning: remove them (their links go with them).
DELETE FROM workflow_steps WHERE kind <> 'prompt';
DROP INDEX workflow_steps_call_workflow;
ALTER TABLE workflow_steps
    DROP CONSTRAINT workflow_steps_kind_fields_check,
    DROP CONSTRAINT workflow_steps_concurrency_check,
    DROP CONSTRAINT workflow_steps_list_path_check,
    DROP CONSTRAINT workflow_steps_input_map_check,
    DROP CONSTRAINT workflow_steps_kind_check,
    DROP COLUMN concurrency,
    DROP COLUMN list_path,
    DROP COLUMN input_map,
    DROP COLUMN call_workflow_id,
    DROP COLUMN kind;
