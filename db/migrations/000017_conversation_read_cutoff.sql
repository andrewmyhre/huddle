-- +goose Up

-- IMM-2538 (the default pending the owner's answer): activity from before
-- read markers existed counts as read. conversation_reads (000016) starts
-- empty and a person with no row has "seen nothing", so every idle
-- conversation that already existed would show as unread on the Sessions
-- dashboard the first time anyone opened it. Markers are per person and
-- cannot be seeded for people who have not signed in, so the cutoff is one
-- instant instead: an event stored at or before it never makes a
-- conversation unread. It is taken once, here, and no code writes it again.
-- The single row is kept single by the key (only_row can only be true).
-- To make old activity unread again, set cutoff to the epoch.
CREATE TABLE conversation_read_cutoff (
    only_row boolean     PRIMARY KEY DEFAULT true CHECK (only_row),
    cutoff   timestamptz NOT NULL
);

INSERT INTO conversation_read_cutoff (cutoff) VALUES (now());

-- +goose Down

DROP TABLE conversation_read_cutoff;
