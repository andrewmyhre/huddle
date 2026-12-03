-- +goose Up

-- IMM-2871: a personal token acts as its user, narrowed by the scopes it was
-- minted with. It is a project_tokens row of scope 'user' that names neither
-- a project nor an organization: created_by is the user (the OIDC subject)
-- it acts as, and permissions holds the chosen scopes, read_sessions and
-- send_messages (the role is Custom, as for an install token). It must
-- expire; the longest lifetime (365 days) is the minting code's check,
-- because it is measured from the moment of minting.
ALTER TABLE project_tokens DROP CONSTRAINT project_tokens_scope_check;
ALTER TABLE project_tokens ADD CONSTRAINT project_tokens_scope_check
    CHECK ((scope = ANY (ARRAY['project'::text, 'organization'::text, 'install'::text, 'user'::text])));

ALTER TABLE project_tokens DROP CONSTRAINT project_tokens_scope_target_check;
ALTER TABLE project_tokens ADD CONSTRAINT project_tokens_scope_target_check
    CHECK ((
        (scope = 'project'::text AND project_id IS NOT NULL AND organization_id IS NULL)
        OR (scope = 'organization'::text AND project_id IS NULL AND organization_id IS NOT NULL)
        OR (scope = ANY (ARRAY['install'::text, 'user'::text]) AND project_id IS NULL AND organization_id IS NULL)
    ));

-- A personal token holds a chosen set of the two scopes (never a role and
-- never a permission of the role graph), always expires, and names its user.
ALTER TABLE project_tokens ADD CONSTRAINT project_tokens_user_check
    CHECK (((scope <> 'user'::text) OR (
        (role = 'Custom'::text)
        AND (expires_at IS NOT NULL)
        AND (created_by <> ''::text)
        AND (permissions IS NOT NULL)
        AND (permissions <@ ARRAY['read_sessions'::text, 'send_messages'::text])
    )));

-- A scope's own names: a user's tokens are unique by name among that user's
-- tokens, revoked ones included, as the other scopes' are.
CREATE UNIQUE INDEX project_tokens_user_name_key ON project_tokens (created_by, name) WHERE (scope = 'user'::text);
CREATE INDEX project_tokens_user_idx ON project_tokens (created_by) WHERE (scope = 'user'::text);

-- A message sent with a personal token is recorded in the project's audit log
-- (kind token, action message): the stored message names the user, since the
-- token is the user, so this row is what tells it from one the person typed.
ALTER TABLE project_audit_events DROP CONSTRAINT project_audit_events_action_check;
ALTER TABLE project_audit_events ADD CONSTRAINT project_audit_events_action_check
    CHECK ((action = ANY (ARRAY['set'::text, 'replace'::text, 'delete'::text, 'enable'::text, 'disable'::text, 'default'::text, 'invite'::text, 'join'::text, 'dismiss'::text, 'leave'::text, 'remove'::text, 'create'::text, 'revoke'::text, 'rotate'::text, 'message'::text])));

-- +goose Down

DELETE FROM project_audit_events WHERE action = 'message';
ALTER TABLE project_audit_events DROP CONSTRAINT project_audit_events_action_check;
ALTER TABLE project_audit_events ADD CONSTRAINT project_audit_events_action_check
    CHECK ((action = ANY (ARRAY['set'::text, 'replace'::text, 'delete'::text, 'enable'::text, 'disable'::text, 'default'::text, 'invite'::text, 'join'::text, 'dismiss'::text, 'leave'::text, 'remove'::text, 'create'::text, 'revoke'::text, 'rotate'::text])));

DELETE FROM project_tokens WHERE scope = 'user';
DROP INDEX project_tokens_user_idx;
DROP INDEX project_tokens_user_name_key;
ALTER TABLE project_tokens DROP CONSTRAINT project_tokens_user_check;
ALTER TABLE project_tokens DROP CONSTRAINT project_tokens_scope_target_check;
ALTER TABLE project_tokens ADD CONSTRAINT project_tokens_scope_target_check
    CHECK ((
        (scope = 'project'::text AND project_id IS NOT NULL AND organization_id IS NULL)
        OR (scope = 'organization'::text AND project_id IS NULL AND organization_id IS NOT NULL)
        OR (scope = 'install'::text AND project_id IS NULL AND organization_id IS NULL)
    ));
ALTER TABLE project_tokens DROP CONSTRAINT project_tokens_scope_check;
ALTER TABLE project_tokens ADD CONSTRAINT project_tokens_scope_check
    CHECK ((scope = ANY (ARRAY['project'::text, 'organization'::text, 'install'::text])));
