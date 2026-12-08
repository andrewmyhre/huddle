-- +goose Up

-- IMM-3113: a catalog image is a registry, a name (the repository) and a tag,
-- so the name can be used on its own. Since IMM-3109 the name column holds the
-- whole floating tag reference, <registry>/<repository>:<tag>, and that stays:
-- pods of the previous release read and write it during a rolling deploy, and
-- the new code keeps writing it, composed from the parts.
--
-- The parts are generated from name, so they are filled for every existing row
-- now and stay right whichever release writes name: an old pod's insert or
-- rename cannot leave them stale. registry is everything before the first /,
-- repository what follows it up to the colon, tag the rest. The builtin stock
-- image's name is a label: its repository is that label and its registry and
-- tag are empty. A name that is not a tag reference (an entry older than
-- IMM-3109 that was not renamed) is the same: repository is the whole name.
--
-- The triple is unique: harness_images_name_unique already makes it so (one
-- name has one split), and the index says it outright.
ALTER TABLE harness_images ADD COLUMN registry text NOT NULL GENERATED ALWAYS AS (
    CASE WHEN builtin THEN '' ELSE COALESCE(substring(name FROM '^([^/]+)/[^:@]+:[^:/]+$'), '') END
) STORED;
ALTER TABLE harness_images ADD COLUMN repository text NOT NULL GENERATED ALWAYS AS (
    CASE WHEN builtin THEN name ELSE COALESCE(substring(name FROM '^[^/]+/([^:@]+):[^:/]+$'), name) END
) STORED;
ALTER TABLE harness_images ADD COLUMN tag text NOT NULL GENERATED ALWAYS AS (
    CASE WHEN builtin THEN '' ELSE COALESCE(substring(name FROM '^[^/]+/[^:@]+:([^:/]+)$'), '') END
) STORED;
CREATE UNIQUE INDEX harness_images_tag_unique ON harness_images (registry, repository, tag);

-- +goose Down

-- name was never changed, so dropping the parts loses nothing.
DROP INDEX harness_images_tag_unique;
ALTER TABLE harness_images DROP COLUMN tag;
ALTER TABLE harness_images DROP COLUMN repository;
ALTER TABLE harness_images DROP COLUMN registry;
