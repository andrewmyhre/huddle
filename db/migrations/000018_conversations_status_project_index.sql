-- +goose Up

-- IMM-2538: the open listing (ListOpenActivity) caps the idle conversations
-- at the 200 most recent that the caller may read. A cap after a filter is
-- only cheap if the rows come out in order, and a prepared statement's
-- generic plan cannot see the filter's values, so its estimate of the rows
-- that pass collapses (measured on pipeline 1209: 7 of 12000) and it scans
-- the table instead of reading conversations_status_updated_at. The query
-- therefore asks, for each project the caller reads, for that project's 200
-- most recent idle conversations, which is an equality on status and on
-- project_id and an order by updated_at: exactly this index, with no sort
-- and no estimate to get wrong. Not CONCURRENTLY, as 000015.
CREATE INDEX conversations_status_project_updated_at
    ON conversations (status, project_id, updated_at DESC, id);

-- +goose Down

DROP INDEX conversations_status_project_updated_at;
