-- +goose Up

-- IMM-3060 (epic IMM-2949): a goal an agent proposes for a session. At most
-- one is pending per session: a new proposal replaces the old. Nothing about
-- the session's goal (session_goals) changes until a person approves it; an
-- approval writes the goal and deletes the proposal in one statement, and a
-- rejection deletes it.
--
-- A table of its own, not columns of session_goals, because a session with no
-- goal has no session_goals row, and a proposal is most useful exactly then.
--
-- The lengths are the goal's (server/sessiongoal.go): an objective of 1 to 300
-- characters, criteria of at most 4000, and a note of at most 1000.
CREATE TABLE session_goal_proposals (
    session_id uuid NOT NULL,
    objective text NOT NULL,
    criteria text DEFAULT ''::text NOT NULL,
    note text DEFAULT ''::text NOT NULL,
    proposed_by text NOT NULL,
    proposed_at timestamp with time zone DEFAULT now() NOT NULL,
    CONSTRAINT session_goal_proposals_pkey PRIMARY KEY (session_id),
    CONSTRAINT session_goal_proposals_session_fkey FOREIGN KEY (session_id) REFERENCES sessions (id) ON DELETE CASCADE,
    CONSTRAINT session_goal_proposals_objective_check CHECK ((char_length(objective) >= 1 AND char_length(objective) <= 300)),
    CONSTRAINT session_goal_proposals_criteria_check CHECK ((char_length(criteria) <= 4000)),
    CONSTRAINT session_goal_proposals_note_check CHECK ((char_length(note) <= 1000)),
    CONSTRAINT session_goal_proposals_proposed_by_check CHECK ((proposed_by <> ''::text))
);

-- +goose Down

DROP TABLE session_goal_proposals;
