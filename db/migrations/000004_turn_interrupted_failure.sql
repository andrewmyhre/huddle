-- +goose Up

-- IMM-2026: a turn cut short on request while the harness keeps running is
-- stored as failure 'turn_interrupted', apart from 'interrupted' (the server
-- ended the harness).
ALTER TABLE conversation_messages DROP CONSTRAINT conversation_messages_failure_check;
ALTER TABLE conversation_messages ADD CONSTRAINT conversation_messages_failure_check
    CHECK (failure = ANY (ARRAY['', 'structured_output_retries', 'structured_output_invalid', 'unattended_tool', 'stopped', 'interrupted', 'turn_interrupted']));

-- +goose Down

UPDATE conversation_messages SET failure = 'interrupted' WHERE failure = 'turn_interrupted';
ALTER TABLE conversation_messages DROP CONSTRAINT conversation_messages_failure_check;
ALTER TABLE conversation_messages ADD CONSTRAINT conversation_messages_failure_check
    CHECK (failure = ANY (ARRAY['', 'structured_output_retries', 'structured_output_invalid', 'unattended_tool', 'stopped', 'interrupted']));
