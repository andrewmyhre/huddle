-- +goose Up

-- IMM-3053: an optional build type on a catalog image (coding, ops, media,
-- ... the docker/<type> folders). A typed image resolves, at launch, to the
-- digest the deploy built for that type (HUDDLE_RUNTIME_KUBERNETES_TYPE_IMAGES),
-- so it follows every deploy with no catalog write. NULL keeps the pinned
-- reference, so existing images change nothing; the reference column stays
-- the fallback for a type the deploy does not build.
ALTER TABLE harness_images ADD COLUMN image_type text;
ALTER TABLE harness_images ADD CONSTRAINT harness_images_type_check
    CHECK (image_type IS NULL OR image_type ~ '^[a-z0-9]+(-[a-z0-9]+)*$' AND char_length(image_type) <= 32);

-- +goose Down

ALTER TABLE harness_images DROP CONSTRAINT harness_images_type_check;
ALTER TABLE harness_images DROP COLUMN image_type;
