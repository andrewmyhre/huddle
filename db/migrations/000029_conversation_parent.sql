-- +goose Up

-- IMM-2652: a conversation started by another (IMM-2650, sub-agents in
-- their own pods) carries a link to its parent. parent_conversation_id is
-- the conversation that started it, parent_tool_call_id the tool call of
-- the parent's that did, and depth how many parents are above it (a child
-- of a root is 1). A root conversation, which is every row stored before
-- this migration, has NULL, NULL and 0. A child goes with its parent
-- (ON DELETE CASCADE), as the rest of a conversation's rows do. A child
-- has a parent and a depth of at least 1, and only a child has a tool
-- call. The cap on depth is the server's (IMM-2650), not the schema's.
ALTER TABLE conversations
    ADD COLUMN parent_conversation_id uuid REFERENCES conversations (id) ON DELETE CASCADE,
    ADD COLUMN parent_tool_call_id    text,
    ADD COLUMN depth                  smallint NOT NULL DEFAULT 0,
    ADD CONSTRAINT conversations_depth_check CHECK (depth >= 0),
    ADD CONSTRAINT conversations_parent_depth_check CHECK ((parent_conversation_id IS NULL) = (depth = 0)),
    ADD CONSTRAINT conversations_parent_tool_call_check CHECK (parent_tool_call_id IS NULL OR parent_conversation_id IS NOT NULL),
    ADD CONSTRAINT conversations_parent_not_self_check CHECK (parent_conversation_id IS DISTINCT FROM id);

-- The cascade stop and the listing of a parent's children read by parent.
CREATE INDEX conversations_parent_conversation_id ON conversations (parent_conversation_id) WHERE parent_conversation_id IS NOT NULL;

-- +goose Down
DROP INDEX conversations_parent_conversation_id;
ALTER TABLE conversations
    DROP CONSTRAINT conversations_parent_not_self_check,
    DROP CONSTRAINT conversations_parent_tool_call_check,
    DROP CONSTRAINT conversations_parent_depth_check,
    DROP CONSTRAINT conversations_depth_check,
    DROP COLUMN depth,
    DROP COLUMN parent_tool_call_id,
    DROP COLUMN parent_conversation_id;
