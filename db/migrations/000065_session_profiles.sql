-- +goose Up

-- IMM-2883: the launch profile a dispatched child runs under ("coder"). A
-- child that is relaunched (an interrupted one resumes after a server
-- restart) must come back under the same profile, or it would start with the
-- full tool set and the project's MCP servers its first launch did not have.
-- A row exists only for a session with a profile; none means the default
-- launch. The name is checked by the server, not here, so a new profile
-- needs no migration.
CREATE TABLE session_profiles (
    session_id uuid NOT NULL,
    profile text NOT NULL,
    CONSTRAINT session_profiles_pkey PRIMARY KEY (session_id),
    CONSTRAINT session_profiles_session_fkey FOREIGN KEY (session_id) REFERENCES sessions(id) ON DELETE CASCADE,
    CONSTRAINT session_profiles_profile_check CHECK ((profile <> ''::text))
);

-- +goose Down
DROP TABLE session_profiles;
