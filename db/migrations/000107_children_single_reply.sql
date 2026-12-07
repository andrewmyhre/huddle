-- +goose Up

-- IMM-3108: a dispatched child is single-reply for good. IMM-3101 cleared
-- single_reply on every child whose result had been handed to its parent so a
-- person could resume it; that was reversed, so those rows go back. Without
-- this they would show Resume, run as ordinary sessions that idle holding a
-- pod, count against the caps and be interrupted rather than failed at a
-- restart. Running it twice changes nothing the second time.
UPDATE sessions SET single_reply = true WHERE parent_session_id IS NOT NULL AND NOT single_reply;

-- +goose Down

-- Nothing to undo: which children IMM-3101 had reopened is not recorded, and
-- a single-reply child is the state every child is meant to be in.
SELECT 1;
