-- +goose Up

-- IMM-3037 (IMM-3033, the graph editor): an optional condition on each answer
-- of a step, the text telling the agent when to pick it, and the canvas place
-- of each step. The place is separate from position (the order, which marks
-- the first step) and NULL means not placed: the editor lays the card out.
-- The bound is the API's too; real numbers, so a drag is not rounded.
ALTER TABLE workflow_step_answers
    ADD COLUMN condition text NOT NULL DEFAULT '',
    ADD CONSTRAINT workflow_step_answers_condition_check CHECK (char_length(condition) <= 1000);

ALTER TABLE workflow_steps
    ADD COLUMN canvas_x double precision,
    ADD COLUMN canvas_y double precision,
    ADD CONSTRAINT workflow_steps_canvas_check CHECK (
        (canvas_x IS NULL) = (canvas_y IS NULL)
        AND (canvas_x IS NULL OR (canvas_x BETWEEN -100000 AND 100000 AND canvas_y BETWEEN -100000 AND 100000))
    );

-- +goose Down

ALTER TABLE workflow_steps
    DROP CONSTRAINT workflow_steps_canvas_check,
    DROP COLUMN canvas_y,
    DROP COLUMN canvas_x;
ALTER TABLE workflow_step_answers
    DROP CONSTRAINT workflow_step_answers_condition_check,
    DROP COLUMN condition;
