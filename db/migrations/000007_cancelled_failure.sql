-- +goose Up

-- IMM-2452: a turn a person cancelled (cancel turn) is stored as failure
-- 'cancelled', apart from 'turn_interrupted' (a send now's cut).
ALTER TABLE conversation_messages DROP CONSTRAINT conversation_messages_failure_check;
ALTER TABLE conversation_messages ADD CONSTRAINT conversation_messages_failure_check
    CHECK (failure = ANY (ARRAY['', 'structured_output_retries', 'structured_output_invalid', 'unattended_tool', 'stopped', 'interrupted', 'turn_interrupted', 'cancelled']));

-- +goose Down

UPDATE conversation_messages SET failure = 'turn_interrupted' WHERE failure = 'cancelled';
ALTER TABLE conversation_messages DROP CONSTRAINT conversation_messages_failure_check;
ALTER TABLE conversation_messages ADD CONSTRAINT conversation_messages_failure_check
    CHECK (failure = ANY (ARRAY['', 'structured_output_retries', 'structured_output_invalid', 'unattended_tool', 'stopped', 'interrupted', 'turn_interrupted']));
