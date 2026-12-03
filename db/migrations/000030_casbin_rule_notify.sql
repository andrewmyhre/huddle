-- +goose Up

-- IMM-2194: every API pod holds the RBAC policy in memory, so a binding
-- written through one pod was missing from the others until they restarted.
-- A pod now LISTENs on the channel below and reloads the policy from this
-- table when it hears a change (db/rbac_sync.go).
--
-- The notification is sent by the table itself, once per statement that
-- changes it, so no write site can forget it: the casbin adapter's writes,
-- the organization store's own SQL in a transaction with another row, and a
-- hand edit all fire it. NOTIFY is queued until the surrounding transaction
-- commits and is dropped if it rolls back, so a listener never reloads a
-- policy that was not stored.
--
-- casbin_rule is core's table (core's own migration, which runs first), and
-- the notification carries no payload: a listener reloads the whole policy.

-- +goose StatementBegin
CREATE FUNCTION casbin_rule_notify() RETURNS trigger
LANGUAGE plpgsql AS $$
BEGIN
    PERFORM pg_notify('casbin_policy_changed', '');
    RETURN NULL;
END
$$;
-- +goose StatementEnd

CREATE TRIGGER casbin_rule_changed
    AFTER INSERT OR UPDATE OR DELETE ON casbin_rule
    FOR EACH STATEMENT EXECUTE FUNCTION casbin_rule_notify();

-- A TRUNCATE is its own event and cannot share a trigger with the row events.
CREATE TRIGGER casbin_rule_truncated
    AFTER TRUNCATE ON casbin_rule
    FOR EACH STATEMENT EXECUTE FUNCTION casbin_rule_notify();

-- +goose Down

DROP TRIGGER casbin_rule_truncated ON casbin_rule;
DROP TRIGGER casbin_rule_changed ON casbin_rule;
DROP FUNCTION casbin_rule_notify();
