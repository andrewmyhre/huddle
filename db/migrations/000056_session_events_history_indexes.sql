-- +goose Up

-- IMM-2830: the backward history read (ListSessionEventsBefore,
-- SessionHasEventsBefore) leaves heartbeat events out. A harness that stays
-- up stores one every few seconds, so a session left running for days holds
-- tens of thousands of them, and the anchor, floor and has-older probes would
-- walk the run of heartbeats behind its last message on every open (about 14
-- thousand rows for the session that reported it). These partial indexes hold
-- no heartbeat, so each probe reads only the events it can return. Not
-- CONCURRENTLY, as 000021: goose runs each migration in a transaction, so event
-- inserts wait while they build.
CREATE INDEX session_events_history_seq_idx
    ON session_events (session_id, seq)
    WHERE kind <> 'heartbeat';

CREATE INDEX session_events_history_received_idx
    ON session_events (session_id, received_at, seq)
    WHERE kind <> 'heartbeat';

-- +goose Down

DROP INDEX session_events_history_received_idx;
DROP INDEX session_events_history_seq_idx;
