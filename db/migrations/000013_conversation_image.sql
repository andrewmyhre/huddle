-- +goose Up

-- IMM-2483 (epic IMM-2481): the harness image a conversation launched with,
-- kept for every resume.
--
-- image_id is the catalog image the create chose, or the project's default
-- when it chose none (HarnessImageAPI.LaunchImage). It has no foreign key: a
-- conversation keeps its image after the project removes it and after the
-- Admin deletes it from the catalog, so the id must outlive the row.
-- image_reference is the reference the first launch ran, and what every
-- resume runs, so a later change to the catalog row does not move a
-- conversation onto another image. The stock image (builtin) is the one
-- exception: its reference is recorded, but a resume runs the deploy's
-- current stock image (HUDDLE_LAB_CLAUDE_IMAGE), as every conversation did
-- before this migration (docs/harness-images.md).
--
-- Rows from before this migration have neither: NULL and empty, which a
-- launch reads as the stock image.
ALTER TABLE conversations ADD COLUMN image_id uuid;
ALTER TABLE conversations ADD COLUMN image_reference text DEFAULT ''::text NOT NULL;
ALTER TABLE conversations ADD CONSTRAINT conversations_image_reference_check
    CHECK ((char_length(image_reference) <= 512));

-- +goose Down

ALTER TABLE conversations DROP CONSTRAINT conversations_image_reference_check;
ALTER TABLE conversations DROP COLUMN image_reference;
ALTER TABLE conversations DROP COLUMN image_id;
