-- +goose Up

-- IMM-3109: the image type is retired (in two releases; this is the first). A catalog image's name is now a
-- floating tag reference (<registry>/huddle-go-harness-<type>:main), the
-- reference stays a digest, and an Admin moves it with Update to latest.
--
-- A typed entry followed the deploy's build of its type, so its name becomes
-- the tag CI now pushes for that type. The registry host is taken from the
-- entry's own reference (the database does not know the allowed prefix; the
-- repository path huddle-go-harness-<type> is the one the pipeline pushes).
-- One entry per type is renamed, the oldest; a name that is too long
-- (the column holds 64 characters) or already taken is left alone, and so is
-- every untyped entry: those keep whatever name they have until an Admin
-- edits it (a name is checked as a tag only when it is set).
UPDATE harness_images h
SET name = c.cand
FROM (
    SELECT id,
           split_part(reference, '/', 1) || '/huddle-go-harness-' || image_type || ':main' AS cand,
           row_number() OVER (PARTITION BY image_type ORDER BY created_at, id) AS rn
    FROM harness_images
    WHERE image_type IS NOT NULL AND NOT builtin
) c
WHERE h.id = c.id AND c.rn = 1 AND char_length(c.cand) <= 64
  AND NOT EXISTS (SELECT 1 FROM harness_images o WHERE o.name = c.cand AND o.id <> h.id);

-- The image_type column stays for this release (IMM-3109): the API's startup
-- carries each typed entry's deploy-built digest into its reference, then
-- clears the type. A later migration drops the column once every environment
-- has booted this release.

-- +goose Down

-- The renamed names stay: a name is only a label, and the old one is not
-- recorded.
SELECT 1;
