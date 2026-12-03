-- +goose Up

-- A token is rotated at most once (IMM-2842): rotated_at is when it was
-- replaced and replaced_by is the replacement, both set in the transaction
-- that mints the replacement and starts the old token's grace. A second
-- rotation of the same token finds rotated_at set and is refused, so two
-- concurrent rotations leave exactly one replacement. The replacement's
-- predecessor is the row whose replaced_by names it, which is how its name
-- gets the next suffix instead of compounding.
ALTER TABLE project_tokens ADD COLUMN rotated_at timestamptz;
ALTER TABLE project_tokens ADD COLUMN replaced_by uuid;
ALTER TABLE project_tokens ADD CONSTRAINT project_tokens_replaced_by_fkey
    FOREIGN KEY (replaced_by) REFERENCES project_tokens(id) ON DELETE SET NULL;
CREATE INDEX project_tokens_replaced_by_idx ON project_tokens (replaced_by) WHERE replaced_by IS NOT NULL;

-- +goose Down

DROP INDEX project_tokens_replaced_by_idx;
ALTER TABLE project_tokens DROP CONSTRAINT project_tokens_replaced_by_fkey;
ALTER TABLE project_tokens DROP COLUMN replaced_by;
ALTER TABLE project_tokens DROP COLUMN rotated_at;
