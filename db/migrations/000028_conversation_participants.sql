-- +goose Up

-- IMM-2606: collaborative sessions. A conversation's participants: the
-- person who started it (role owner, always joined) and the people invited
-- to it (role participant). user_id is the person's OIDC subject, as in
-- conversation_reads; a project token is never a participant, so the CHECK
-- refuses an empty subject and one that starts with token: (the users
-- table's own rule). A row goes with its conversation.
--
-- state: invited (offered, not yet answered), joined, left (a participant
-- who left) or dismissed (an invitee who declined). A left or dismissed row
-- is kept so a later invitation reuses it; removing a participant or
-- cancelling an invitation deletes the row. invited_by is who offered it
-- ('' on an owner row). invite_message_n is the message whose @mention
-- invited the person, when one did: the invitation shows it.
CREATE TABLE conversation_participants (
    conversation_id  uuid        NOT NULL REFERENCES conversations (id) ON DELETE CASCADE,
    user_id          text        NOT NULL,
    role             text        NOT NULL,
    state            text        NOT NULL,
    invited_by       text        NOT NULL DEFAULT '',
    invited_at       timestamptz NOT NULL DEFAULT now(),
    joined_at        timestamptz,
    left_at          timestamptz,
    invite_message_n integer,
    PRIMARY KEY (conversation_id, user_id),
    CONSTRAINT conversation_participants_user_check CHECK (user_id <> '' AND user_id NOT LIKE 'token:%'),
    CONSTRAINT conversation_participants_role_check CHECK (role IN ('owner', 'participant')),
    CONSTRAINT conversation_participants_state_check CHECK (state IN ('invited', 'joined', 'left', 'dismissed')),
    CONSTRAINT conversation_participants_owner_check CHECK (role <> 'owner' OR state = 'joined'),
    CONSTRAINT conversation_participants_joined_check CHECK ((state NOT IN ('joined', 'left')) OR joined_at IS NOT NULL)
);

-- "My sessions" and "my invitations" read by person and state.
CREATE INDEX conversation_participants_user_state ON conversation_participants (user_id, state);

-- The people a message @mentioned (user ids, participants and invitees
-- alike), recorded when the message is accepted. A mention notifies a
-- participant (later) and invites anyone else.
CREATE TABLE conversation_message_mentions (
    conversation_id uuid    NOT NULL REFERENCES conversations (id) ON DELETE CASCADE,
    n               integer NOT NULL,
    user_id         text    NOT NULL,
    PRIMARY KEY (conversation_id, n, user_id),
    CONSTRAINT conversation_message_mentions_user_check CHECK (user_id <> '' AND user_id NOT LIKE 'token:%')
);

-- Every conversation a person starts has its owner row, in the same
-- transaction as the conversation, whichever query inserted it. One a
-- project token starts has none.
-- +goose StatementBegin
CREATE FUNCTION conversations_add_owner() RETURNS trigger
LANGUAGE plpgsql AS $$
BEGIN
    IF NEW.created_by <> '' AND NEW.created_by NOT LIKE 'token:%' THEN
        INSERT INTO conversation_participants (conversation_id, user_id, role, state, invited_by, invited_at, joined_at)
        VALUES (NEW.id, NEW.created_by, 'owner', 'joined', '', NEW.created_at, NEW.created_at)
        ON CONFLICT (conversation_id, user_id) DO NOTHING;
    END IF;
    RETURN NEW;
END
$$;
-- +goose StatementEnd

CREATE TRIGGER conversations_add_owner AFTER INSERT ON conversations
    FOR EACH ROW EXECUTE FUNCTION conversations_add_owner();

-- Backfill: each existing conversation's creator is its owner, joined.
INSERT INTO conversation_participants (conversation_id, user_id, role, state, invited_by, invited_at, joined_at)
SELECT id, created_by, 'owner', 'joined', '', created_at, created_at
FROM conversations
WHERE created_by <> '' AND created_by NOT LIKE 'token:%'
ON CONFLICT (conversation_id, user_id) DO NOTHING;

-- Participant changes join the project's audit: kind participant, the
-- action invite, join, dismiss, leave or remove (cancelling an invitation
-- is a remove), the subject 'conversation <id>: <user id>' cut to 200.
ALTER TABLE project_audit_events DROP CONSTRAINT project_audit_events_kind_check;
ALTER TABLE project_audit_events ADD CONSTRAINT project_audit_events_kind_check
    CHECK ((kind = ANY (ARRAY['secret'::text, 'egress'::text, 'image'::text, 'permission_mode'::text, 'instructions'::text, 'conversation_title'::text, 'participant'::text])));
ALTER TABLE project_audit_events DROP CONSTRAINT project_audit_events_action_check;
ALTER TABLE project_audit_events ADD CONSTRAINT project_audit_events_action_check
    CHECK ((action = ANY (ARRAY['set'::text, 'replace'::text, 'delete'::text, 'enable'::text, 'disable'::text, 'default'::text, 'invite'::text, 'join'::text, 'dismiss'::text, 'leave'::text, 'remove'::text])));

-- +goose Down

DELETE FROM project_audit_events WHERE kind = 'participant';
ALTER TABLE project_audit_events DROP CONSTRAINT project_audit_events_action_check;
ALTER TABLE project_audit_events ADD CONSTRAINT project_audit_events_action_check
    CHECK ((action = ANY (ARRAY['set'::text, 'replace'::text, 'delete'::text, 'enable'::text, 'disable'::text, 'default'::text])));
ALTER TABLE project_audit_events DROP CONSTRAINT project_audit_events_kind_check;
ALTER TABLE project_audit_events ADD CONSTRAINT project_audit_events_kind_check
    CHECK ((kind = ANY (ARRAY['secret'::text, 'egress'::text, 'image'::text, 'permission_mode'::text, 'instructions'::text, 'conversation_title'::text])));
DROP TRIGGER conversations_add_owner ON conversations;
DROP FUNCTION conversations_add_owner();
DROP TABLE conversation_message_mentions;
DROP TABLE conversation_participants;
