-- +goose Up

-- IMM-3087 (epic IMM-3084): the kube driver injects the harness into a toolbox
-- image at launch.
--
-- harness_images.toolbox marks a catalog image as a toolbox: an image with no
-- harness in it, which gets the harness from an init container. false (the
-- default, and every existing row) keeps the old path, the harness baked into
-- the image.
ALTER TABLE harness_images ADD COLUMN toolbox boolean DEFAULT false NOT NULL;

-- session_harness_cli is the harness CLI image (a digest-pinned reference) a
-- session's first launch injected. A resume reads it and injects the same one,
-- so a session keeps the harness it started on across a deploy. No row: the
-- session never ran an injected launch. A table of its own, not a column of
-- sessions, for the reason session_goals is one: many queries list the columns
-- of sessions by name, and deleting the session deletes its row.
CREATE TABLE session_harness_cli (
    session_id uuid NOT NULL,
    image text NOT NULL,
    recorded_at timestamp with time zone DEFAULT now() NOT NULL,
    CONSTRAINT session_harness_cli_pkey PRIMARY KEY (session_id),
    CONSTRAINT session_harness_cli_session_fkey FOREIGN KEY (session_id) REFERENCES sessions (id) ON DELETE CASCADE,
    CONSTRAINT session_harness_cli_image_check CHECK ((char_length(image) >= 1 AND char_length(image) <= 255))
);

-- +goose Down

DROP TABLE session_harness_cli;
ALTER TABLE harness_images DROP COLUMN toolbox;
