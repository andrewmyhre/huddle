-- +goose Up

-- IMM-3094: optional pod resource limits on a profile and on a workflow step,
-- as Kubernetes quantities ("4Gi", "1500m"), the same fields and rules as a
-- harness image's (migration 000025, runtime.Resources.Check). NULL keeps the
-- next layer's value: a step's value overrides its profile's, which overrides
-- the image's (or the driver's default). The server checks the quantities and
-- ceilings; the length check is only a backstop.
ALTER TABLE profiles ADD COLUMN memory_limit text;
ALTER TABLE profiles ADD COLUMN memory_request text;
ALTER TABLE profiles ADD COLUMN cpu_limit text;
ALTER TABLE profiles ADD CONSTRAINT profiles_resources_check
    CHECK ((char_length(memory_limit) <= 32 AND char_length(memory_request) <= 32 AND char_length(cpu_limit) <= 32));

ALTER TABLE workflow_steps ADD COLUMN memory_limit text;
ALTER TABLE workflow_steps ADD COLUMN memory_request text;
ALTER TABLE workflow_steps ADD COLUMN cpu_limit text;
ALTER TABLE workflow_steps ADD CONSTRAINT workflow_steps_resources_check
    CHECK ((char_length(memory_limit) <= 32 AND char_length(memory_request) <= 32 AND char_length(cpu_limit) <= 32));

-- The limits a dispatched child or a workflow step session was launched with,
-- as resolved then (its profile's, overridden by its step's), so a resume
-- (an interrupted session relaunched) gets the same pod. A row exists only for
-- a session with at least one limit. Fields that are NULL fall to the image's.
CREATE TABLE session_resources (
    session_id uuid NOT NULL,
    memory_limit text,
    memory_request text,
    cpu_limit text,
    CONSTRAINT session_resources_pkey PRIMARY KEY (session_id),
    CONSTRAINT session_resources_session_fkey FOREIGN KEY (session_id) REFERENCES sessions(id) ON DELETE CASCADE,
    CONSTRAINT session_resources_check CHECK ((char_length(memory_limit) <= 32 AND char_length(memory_request) <= 32 AND char_length(cpu_limit) <= 32))
);

-- +goose Down
DROP TABLE session_resources;
ALTER TABLE workflow_steps DROP CONSTRAINT workflow_steps_resources_check;
ALTER TABLE workflow_steps DROP COLUMN cpu_limit;
ALTER TABLE workflow_steps DROP COLUMN memory_request;
ALTER TABLE workflow_steps DROP COLUMN memory_limit;
ALTER TABLE profiles DROP CONSTRAINT profiles_resources_check;
ALTER TABLE profiles DROP COLUMN cpu_limit;
ALTER TABLE profiles DROP COLUMN memory_request;
ALTER TABLE profiles DROP COLUMN memory_limit;
