-- +goose Up

-- IMM-2495: the cross-project listing (ListActivity, GET /api/v1/activity)
-- filters conversations by status and orders them by updated_at, id across
-- every project the caller reads. The only index before this one is the
-- per-project conversations_project_id_updated_at, so the listing scanned
-- the whole table. The Sessions dashboard (epic IMM-2494) asks for the
-- running and queued ones, a small share of a table that grows by every
-- conversation that ever ended: led by status, the listing reads only the
-- rows of the statuses asked for, in updated_at order within each. Not
-- CONCURRENTLY: goose runs each migration in a transaction, and the build
-- locks only conversations writes while it runs.
CREATE INDEX conversations_status_updated_at
    ON conversations (status, updated_at DESC, id);

-- +goose Down

DROP INDEX conversations_status_updated_at;
