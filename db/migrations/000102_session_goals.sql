-- +goose Up

-- IMM-3057 (epic IMM-2949): a session's goal. The owner sets a short objective
-- and free-text criteria that say it is done; the status is active, met (with
-- the agent's evidence), blocked (with the agent's reason) or cleared.
--
-- A table of its own, not columns of sessions, for the reason
-- session_subscription_shares is one: many queries list the columns of
-- sessions by name, and deleting the session deletes its row. At most one goal
-- per session. A cleared goal keeps its row (status cleared), so the last
-- objective is still known; setting a goal again replaces it.
--
-- The lengths are the API's (server/sessiongoal.go): an objective of 1 to 300
-- characters, criteria, evidence and reason of at most 4000 each.
CREATE TABLE session_goals (
    session_id uuid NOT NULL,
    objective text NOT NULL,
    criteria text DEFAULT ''::text NOT NULL,
    status text DEFAULT 'active'::text NOT NULL,
    evidence text DEFAULT ''::text NOT NULL,
    reason text DEFAULT ''::text NOT NULL,
    updated_by text NOT NULL,
    updated_at timestamp with time zone DEFAULT now() NOT NULL,
    CONSTRAINT session_goals_pkey PRIMARY KEY (session_id),
    CONSTRAINT session_goals_session_fkey FOREIGN KEY (session_id) REFERENCES sessions (id) ON DELETE CASCADE,
    CONSTRAINT session_goals_objective_check CHECK ((char_length(objective) >= 1 AND char_length(objective) <= 300)),
    CONSTRAINT session_goals_criteria_check CHECK ((char_length(criteria) <= 4000)),
    CONSTRAINT session_goals_status_check CHECK ((status = ANY (ARRAY['active'::text, 'met'::text, 'blocked'::text, 'cleared'::text]))),
    CONSTRAINT session_goals_evidence_check CHECK ((char_length(evidence) <= 4000)),
    CONSTRAINT session_goals_reason_check CHECK ((char_length(reason) <= 4000)),
    CONSTRAINT session_goals_updated_by_check CHECK ((updated_by <> ''::text))
);

-- +goose Down

DROP TABLE session_goals;
