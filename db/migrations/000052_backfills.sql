-- +goose Up

-- IMM-2740 (plan item 3h of docs/personal-organization.md, epic IMM-2724):
-- the completion record of a one-shot, once-per-environment startup job. The
-- personal-organization backfill writes its row when it has covered every
-- user, so a later startup does nothing and never recreates a personal
-- organization an Admin deleted. A run that fails leaves no row and reruns.
CREATE TABLE backfills (
    name text PRIMARY KEY,
    completed_at timestamptz NOT NULL DEFAULT now(),
    CONSTRAINT backfills_name_check CHECK (name <> '')
);

-- +goose Down

DROP TABLE backfills;
