-- +goose Up

-- IMM-2663 (epic IMM-2199): the conversation tables and columns become
-- session ones. Renames only: no row is read or rewritten, every foreign
-- key, index and check keeps its definition and moves with its table, and
-- each rename takes only a brief ACCESS EXCLUSIVE lock.
--
-- Constraint and index names carry the table's name, so they are renamed
-- too. The owner-row trigger function is recreated, because a plpgsql body
-- is text that a rename does not rewrite.
--
-- Rollout: an API pod of the previous release still runs the old SQL and
-- fails against this schema until it is replaced, so the old and new pods
-- of a rolling update disagree for a short window.
--
-- Not renamed, because they are stored data and not schema names: the
-- project_audit_events kind 'conversation_title' and the audit subject text.

ALTER TABLE conversations RENAME TO sessions;
ALTER TABLE conversation_attachments RENAME TO session_attachments;
ALTER TABLE conversation_events RENAME TO session_events;
ALTER TABLE conversation_messages RENAME TO session_messages;
ALTER TABLE conversation_reads RENAME TO session_reads;
ALTER TABLE conversation_read_cutoff RENAME TO session_read_cutoff;
ALTER TABLE conversation_permission_modes RENAME TO session_permission_modes;
ALTER TABLE conversation_dismissals RENAME TO session_dismissals;
ALTER TABLE conversation_participants RENAME TO session_participants;
ALTER TABLE conversation_message_mentions RENAME TO session_message_mentions;

ALTER TABLE session_attachments RENAME COLUMN conversation_id TO session_id;
ALTER TABLE session_events RENAME COLUMN conversation_id TO session_id;
ALTER TABLE session_messages RENAME COLUMN conversation_id TO session_id;
ALTER TABLE session_reads RENAME COLUMN conversation_id TO session_id;
ALTER TABLE session_permission_modes RENAME COLUMN conversation_id TO session_id;
ALTER TABLE session_dismissals RENAME COLUMN conversation_id TO session_id;
ALTER TABLE session_participants RENAME COLUMN conversation_id TO session_id;
ALTER TABLE session_message_mentions RENAME COLUMN conversation_id TO session_id;
ALTER TABLE sessions RENAME COLUMN parent_conversation_id TO parent_session_id;

ALTER TABLE session_attachments RENAME CONSTRAINT conversation_attachments_pkey TO session_attachments_pkey;
ALTER TABLE session_attachments RENAME CONSTRAINT conversation_attachments_conversation_id_fkey TO session_attachments_session_id_fkey;
ALTER TABLE session_events RENAME CONSTRAINT conversation_events_pkey TO session_events_pkey;
ALTER TABLE session_events RENAME CONSTRAINT conversation_events_conversation_id_fkey TO session_events_session_id_fkey;
ALTER TABLE session_messages RENAME CONSTRAINT conversation_messages_pkey TO session_messages_pkey;
ALTER TABLE session_messages RENAME CONSTRAINT conversation_messages_conversation_id_fkey TO session_messages_session_id_fkey;
ALTER TABLE session_messages RENAME CONSTRAINT conversation_messages_failure_check TO session_messages_failure_check;
ALTER TABLE session_messages RENAME CONSTRAINT conversation_messages_idempotency_key_check TO session_messages_idempotency_key_check;
ALTER TABLE session_messages RENAME CONSTRAINT conversation_messages_idempotency_key_hash TO session_messages_idempotency_key_hash;
ALTER TABLE session_messages RENAME CONSTRAINT conversation_messages_n_check TO session_messages_n_check;
ALTER TABLE session_messages RENAME CONSTRAINT conversation_messages_output_schema_check TO session_messages_output_schema_check;
ALTER TABLE session_messages RENAME CONSTRAINT conversation_messages_request_hash_check TO session_messages_request_hash_check;
ALTER TABLE session_messages RENAME CONSTRAINT conversation_messages_temperature_check TO session_messages_temperature_check;
ALTER TABLE sessions RENAME CONSTRAINT conversations_pkey TO sessions_pkey;
ALTER TABLE sessions RENAME CONSTRAINT conversations_project_id_fkey TO sessions_project_id_fkey;
ALTER TABLE sessions RENAME CONSTRAINT conversations_provider_id_fkey TO sessions_provider_id_fkey;
ALTER TABLE sessions RENAME CONSTRAINT conversations_generation_check TO sessions_generation_check;
ALTER TABLE sessions RENAME CONSTRAINT conversations_idempotency_key_check TO sessions_idempotency_key_check;
ALTER TABLE sessions RENAME CONSTRAINT conversations_idempotency_key_hash TO sessions_idempotency_key_hash;
ALTER TABLE sessions RENAME CONSTRAINT conversations_request_hash_check TO sessions_request_hash_check;
ALTER TABLE sessions RENAME CONSTRAINT conversations_status_check TO sessions_status_check;
ALTER TABLE sessions RENAME CONSTRAINT conversations_image_reference_check TO sessions_image_reference_check;
ALTER TABLE sessions RENAME CONSTRAINT conversations_parent_conversation_id_fkey TO sessions_parent_session_id_fkey;
ALTER TABLE sessions RENAME CONSTRAINT conversations_depth_check TO sessions_depth_check;
ALTER TABLE sessions RENAME CONSTRAINT conversations_parent_depth_check TO sessions_parent_depth_check;
ALTER TABLE sessions RENAME CONSTRAINT conversations_parent_tool_call_check TO sessions_parent_tool_call_check;
ALTER TABLE sessions RENAME CONSTRAINT conversations_parent_not_self_check TO sessions_parent_not_self_check;
ALTER TABLE session_reads RENAME CONSTRAINT conversation_reads_pkey TO session_reads_pkey;
ALTER TABLE session_reads RENAME CONSTRAINT conversation_reads_conversation_id_fkey TO session_reads_session_id_fkey;
ALTER TABLE session_reads RENAME CONSTRAINT conversation_reads_seq_check TO session_reads_seq_check;
ALTER TABLE session_permission_modes RENAME CONSTRAINT conversation_permission_modes_pkey TO session_permission_modes_pkey;
ALTER TABLE session_permission_modes RENAME CONSTRAINT conversation_permission_modes_conversation_fkey TO session_permission_modes_session_fkey;
ALTER TABLE session_permission_modes RENAME CONSTRAINT conversation_permission_modes_mode_check TO session_permission_modes_mode_check;
ALTER TABLE session_permission_modes RENAME CONSTRAINT conversation_permission_modes_previous_check TO session_permission_modes_previous_check;
ALTER TABLE session_permission_modes RENAME CONSTRAINT conversation_permission_modes_set_by_check TO session_permission_modes_set_by_check;
ALTER TABLE session_dismissals RENAME CONSTRAINT conversation_dismissals_pkey TO session_dismissals_pkey;
ALTER TABLE session_dismissals RENAME CONSTRAINT conversation_dismissals_conversation_id_fkey TO session_dismissals_session_id_fkey;
ALTER TABLE session_participants RENAME CONSTRAINT conversation_participants_pkey TO session_participants_pkey;
ALTER TABLE session_participants RENAME CONSTRAINT conversation_participants_conversation_id_fkey TO session_participants_session_id_fkey;
ALTER TABLE session_participants RENAME CONSTRAINT conversation_participants_user_check TO session_participants_user_check;
ALTER TABLE session_participants RENAME CONSTRAINT conversation_participants_role_check TO session_participants_role_check;
ALTER TABLE session_participants RENAME CONSTRAINT conversation_participants_state_check TO session_participants_state_check;
ALTER TABLE session_participants RENAME CONSTRAINT conversation_participants_owner_check TO session_participants_owner_check;
ALTER TABLE session_participants RENAME CONSTRAINT conversation_participants_joined_check TO session_participants_joined_check;
ALTER TABLE session_message_mentions RENAME CONSTRAINT conversation_message_mentions_pkey TO session_message_mentions_pkey;
ALTER TABLE session_message_mentions RENAME CONSTRAINT conversation_message_mentions_conversation_id_fkey TO session_message_mentions_session_id_fkey;
ALTER TABLE session_message_mentions RENAME CONSTRAINT conversation_message_mentions_user_check TO session_message_mentions_user_check;
ALTER TABLE session_read_cutoff RENAME CONSTRAINT conversation_read_cutoff_pkey TO session_read_cutoff_pkey;
ALTER TABLE session_read_cutoff RENAME CONSTRAINT conversation_read_cutoff_only_row_check TO session_read_cutoff_only_row_check;

ALTER INDEX conversation_attachments_conversation_id RENAME TO session_attachments_session_id;
ALTER INDEX conversation_messages_idempotency_key RENAME TO session_messages_idempotency_key;
ALTER INDEX conversations_idempotency_key RENAME TO sessions_idempotency_key;
ALTER INDEX conversations_project_id_updated_at RENAME TO sessions_project_id_updated_at;
ALTER INDEX conversation_messages_open_requests RENAME TO session_messages_open_requests;
ALTER INDEX conversation_events_context_usage_idx RENAME TO session_events_context_usage_idx;
ALTER INDEX conversations_status_updated_at RENAME TO sessions_status_updated_at;
ALTER INDEX conversations_status_project_updated_at RENAME TO sessions_status_project_updated_at;
ALTER INDEX conversation_events_received_idx RENAME TO session_events_received_idx;
ALTER INDEX conversation_participants_user_state RENAME TO session_participants_user_state;
ALTER INDEX conversations_parent_conversation_id RENAME TO sessions_parent_session_id;

-- Postgres 18 names the NOT NULL constraints (<table>_<column>_not_null), so
-- they carry the old table name too; earlier versions have none and this
-- loop finds nothing.
-- +goose StatementBegin
DO $$
DECLARE r record;
BEGIN
    FOR r IN
        SELECT c.relname AS tbl, k.conname AS name
        FROM pg_constraint k
        JOIN pg_class c ON c.oid = k.conrelid
        JOIN pg_namespace n ON n.oid = c.relnamespace
        WHERE n.nspname = current_schema() AND k.contype = 'n'
          AND c.relname IN ('sessions', 'session_attachments', 'session_events', 'session_messages', 'session_reads', 'session_read_cutoff', 'session_permission_modes', 'session_dismissals', 'session_participants', 'session_message_mentions')
          AND k.conname LIKE '%conversation%'
    LOOP
        EXECUTE format('ALTER TABLE %I RENAME CONSTRAINT %I TO %I', r.tbl, r.name, replace(replace(r.name, 'conversations', 'sessions'), 'conversation', 'session'));
    END LOOP;
END
$$;
-- +goose StatementEnd

ALTER TRIGGER conversations_add_owner ON sessions RENAME TO sessions_add_owner;
ALTER FUNCTION conversations_add_owner() RENAME TO sessions_add_owner;

-- +goose StatementBegin
CREATE OR REPLACE FUNCTION sessions_add_owner() RETURNS trigger
LANGUAGE plpgsql AS $$
BEGIN
    IF NEW.created_by <> '' AND NEW.created_by NOT LIKE 'token:%' THEN
        INSERT INTO session_participants (session_id, user_id, role, state, invited_by, invited_at, joined_at)
        VALUES (NEW.id, NEW.created_by, 'owner', 'joined', '', NEW.created_at, NEW.created_at)
        ON CONFLICT (session_id, user_id) DO NOTHING;
    END IF;
    RETURN NEW;
END
$$;
-- +goose StatementEnd

-- +goose Down

-- The NOT NULL constraints Postgres 18 names go back first, while the tables
-- still have their session names.
-- +goose StatementBegin
DO $$
DECLARE r record;
BEGIN
    FOR r IN
        SELECT c.relname AS tbl, k.conname AS name
        FROM pg_constraint k
        JOIN pg_class c ON c.oid = k.conrelid
        JOIN pg_namespace n ON n.oid = c.relnamespace
        WHERE n.nspname = current_schema() AND k.contype = 'n'
          AND c.relname IN ('sessions', 'session_attachments', 'session_events', 'session_messages', 'session_reads', 'session_read_cutoff', 'session_permission_modes', 'session_dismissals', 'session_participants', 'session_message_mentions')
          AND k.conname LIKE '%session%'
    LOOP
        EXECUTE format('ALTER TABLE %I RENAME CONSTRAINT %I TO %I', r.tbl, r.name, replace(replace(r.name, 'sessions', 'conversations'), 'session', 'conversation'));
    END LOOP;
END
$$;
-- +goose StatementEnd

ALTER INDEX sessions_parent_session_id RENAME TO conversations_parent_conversation_id;
ALTER INDEX session_participants_user_state RENAME TO conversation_participants_user_state;
ALTER INDEX session_events_received_idx RENAME TO conversation_events_received_idx;
ALTER INDEX sessions_status_project_updated_at RENAME TO conversations_status_project_updated_at;
ALTER INDEX sessions_status_updated_at RENAME TO conversations_status_updated_at;
ALTER INDEX session_events_context_usage_idx RENAME TO conversation_events_context_usage_idx;
ALTER INDEX session_messages_open_requests RENAME TO conversation_messages_open_requests;
ALTER INDEX sessions_project_id_updated_at RENAME TO conversations_project_id_updated_at;
ALTER INDEX sessions_idempotency_key RENAME TO conversations_idempotency_key;
ALTER INDEX session_messages_idempotency_key RENAME TO conversation_messages_idempotency_key;
ALTER INDEX session_attachments_session_id RENAME TO conversation_attachments_conversation_id;

ALTER TABLE session_read_cutoff RENAME CONSTRAINT session_read_cutoff_only_row_check TO conversation_read_cutoff_only_row_check;
ALTER TABLE session_read_cutoff RENAME CONSTRAINT session_read_cutoff_pkey TO conversation_read_cutoff_pkey;
ALTER TABLE session_message_mentions RENAME CONSTRAINT session_message_mentions_user_check TO conversation_message_mentions_user_check;
ALTER TABLE session_message_mentions RENAME CONSTRAINT session_message_mentions_session_id_fkey TO conversation_message_mentions_conversation_id_fkey;
ALTER TABLE session_message_mentions RENAME CONSTRAINT session_message_mentions_pkey TO conversation_message_mentions_pkey;
ALTER TABLE session_participants RENAME CONSTRAINT session_participants_joined_check TO conversation_participants_joined_check;
ALTER TABLE session_participants RENAME CONSTRAINT session_participants_owner_check TO conversation_participants_owner_check;
ALTER TABLE session_participants RENAME CONSTRAINT session_participants_state_check TO conversation_participants_state_check;
ALTER TABLE session_participants RENAME CONSTRAINT session_participants_role_check TO conversation_participants_role_check;
ALTER TABLE session_participants RENAME CONSTRAINT session_participants_user_check TO conversation_participants_user_check;
ALTER TABLE session_participants RENAME CONSTRAINT session_participants_session_id_fkey TO conversation_participants_conversation_id_fkey;
ALTER TABLE session_participants RENAME CONSTRAINT session_participants_pkey TO conversation_participants_pkey;
ALTER TABLE session_dismissals RENAME CONSTRAINT session_dismissals_session_id_fkey TO conversation_dismissals_conversation_id_fkey;
ALTER TABLE session_dismissals RENAME CONSTRAINT session_dismissals_pkey TO conversation_dismissals_pkey;
ALTER TABLE session_permission_modes RENAME CONSTRAINT session_permission_modes_set_by_check TO conversation_permission_modes_set_by_check;
ALTER TABLE session_permission_modes RENAME CONSTRAINT session_permission_modes_previous_check TO conversation_permission_modes_previous_check;
ALTER TABLE session_permission_modes RENAME CONSTRAINT session_permission_modes_mode_check TO conversation_permission_modes_mode_check;
ALTER TABLE session_permission_modes RENAME CONSTRAINT session_permission_modes_session_fkey TO conversation_permission_modes_conversation_fkey;
ALTER TABLE session_permission_modes RENAME CONSTRAINT session_permission_modes_pkey TO conversation_permission_modes_pkey;
ALTER TABLE session_reads RENAME CONSTRAINT session_reads_seq_check TO conversation_reads_seq_check;
ALTER TABLE session_reads RENAME CONSTRAINT session_reads_session_id_fkey TO conversation_reads_conversation_id_fkey;
ALTER TABLE session_reads RENAME CONSTRAINT session_reads_pkey TO conversation_reads_pkey;
ALTER TABLE sessions RENAME CONSTRAINT sessions_parent_not_self_check TO conversations_parent_not_self_check;
ALTER TABLE sessions RENAME CONSTRAINT sessions_parent_tool_call_check TO conversations_parent_tool_call_check;
ALTER TABLE sessions RENAME CONSTRAINT sessions_parent_depth_check TO conversations_parent_depth_check;
ALTER TABLE sessions RENAME CONSTRAINT sessions_depth_check TO conversations_depth_check;
ALTER TABLE sessions RENAME CONSTRAINT sessions_parent_session_id_fkey TO conversations_parent_conversation_id_fkey;
ALTER TABLE sessions RENAME CONSTRAINT sessions_image_reference_check TO conversations_image_reference_check;
ALTER TABLE sessions RENAME CONSTRAINT sessions_status_check TO conversations_status_check;
ALTER TABLE sessions RENAME CONSTRAINT sessions_request_hash_check TO conversations_request_hash_check;
ALTER TABLE sessions RENAME CONSTRAINT sessions_idempotency_key_hash TO conversations_idempotency_key_hash;
ALTER TABLE sessions RENAME CONSTRAINT sessions_idempotency_key_check TO conversations_idempotency_key_check;
ALTER TABLE sessions RENAME CONSTRAINT sessions_generation_check TO conversations_generation_check;
ALTER TABLE sessions RENAME CONSTRAINT sessions_provider_id_fkey TO conversations_provider_id_fkey;
ALTER TABLE sessions RENAME CONSTRAINT sessions_project_id_fkey TO conversations_project_id_fkey;
ALTER TABLE sessions RENAME CONSTRAINT sessions_pkey TO conversations_pkey;
ALTER TABLE session_messages RENAME CONSTRAINT session_messages_temperature_check TO conversation_messages_temperature_check;
ALTER TABLE session_messages RENAME CONSTRAINT session_messages_request_hash_check TO conversation_messages_request_hash_check;
ALTER TABLE session_messages RENAME CONSTRAINT session_messages_output_schema_check TO conversation_messages_output_schema_check;
ALTER TABLE session_messages RENAME CONSTRAINT session_messages_n_check TO conversation_messages_n_check;
ALTER TABLE session_messages RENAME CONSTRAINT session_messages_idempotency_key_hash TO conversation_messages_idempotency_key_hash;
ALTER TABLE session_messages RENAME CONSTRAINT session_messages_idempotency_key_check TO conversation_messages_idempotency_key_check;
ALTER TABLE session_messages RENAME CONSTRAINT session_messages_failure_check TO conversation_messages_failure_check;
ALTER TABLE session_messages RENAME CONSTRAINT session_messages_session_id_fkey TO conversation_messages_conversation_id_fkey;
ALTER TABLE session_messages RENAME CONSTRAINT session_messages_pkey TO conversation_messages_pkey;
ALTER TABLE session_events RENAME CONSTRAINT session_events_session_id_fkey TO conversation_events_conversation_id_fkey;
ALTER TABLE session_events RENAME CONSTRAINT session_events_pkey TO conversation_events_pkey;
ALTER TABLE session_attachments RENAME CONSTRAINT session_attachments_session_id_fkey TO conversation_attachments_conversation_id_fkey;
ALTER TABLE session_attachments RENAME CONSTRAINT session_attachments_pkey TO conversation_attachments_pkey;

ALTER TABLE sessions RENAME COLUMN parent_session_id TO parent_conversation_id;
ALTER TABLE session_message_mentions RENAME COLUMN session_id TO conversation_id;
ALTER TABLE session_participants RENAME COLUMN session_id TO conversation_id;
ALTER TABLE session_dismissals RENAME COLUMN session_id TO conversation_id;
ALTER TABLE session_permission_modes RENAME COLUMN session_id TO conversation_id;
ALTER TABLE session_reads RENAME COLUMN session_id TO conversation_id;
ALTER TABLE session_messages RENAME COLUMN session_id TO conversation_id;
ALTER TABLE session_events RENAME COLUMN session_id TO conversation_id;
ALTER TABLE session_attachments RENAME COLUMN session_id TO conversation_id;

ALTER TABLE session_message_mentions RENAME TO conversation_message_mentions;
ALTER TABLE session_participants RENAME TO conversation_participants;
ALTER TABLE session_dismissals RENAME TO conversation_dismissals;
ALTER TABLE session_permission_modes RENAME TO conversation_permission_modes;
ALTER TABLE session_read_cutoff RENAME TO conversation_read_cutoff;
ALTER TABLE session_reads RENAME TO conversation_reads;
ALTER TABLE session_messages RENAME TO conversation_messages;
ALTER TABLE session_events RENAME TO conversation_events;
ALTER TABLE session_attachments RENAME TO conversation_attachments;
ALTER TABLE sessions RENAME TO conversations;

ALTER TRIGGER sessions_add_owner ON conversations RENAME TO conversations_add_owner;
ALTER FUNCTION sessions_add_owner() RENAME TO conversations_add_owner;

-- +goose StatementBegin
CREATE OR REPLACE FUNCTION conversations_add_owner() RETURNS trigger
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
