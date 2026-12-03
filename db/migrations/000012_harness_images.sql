-- +goose Up

-- IMM-2482 (epic IMM-2481): the global catalog of harness images, the
-- images each project allows with its default, and an instance-level audit
-- of the catalog.
--
-- harness_images is the catalog, managed by the global Admin (HarnessImages).
-- A row's reference is a digest-pinned image under the allowed registry
-- path prefix (HUDDLE_RUNTIME_KUBERNETES_IMAGE_PREFIX); the API checks that
-- shape, the kube driver and admission check it again. The one builtin row
-- is the stock harness: its reference is empty here and resolves, wherever
-- it is read, to the image the deploy sets (HUDDLE_LAB_CLAUDE_IMAGE), so
-- every deploy keeps updating it. It cannot be deleted and its reference
-- cannot be set.
CREATE TABLE harness_images (
    id uuid NOT NULL,
    name text NOT NULL,
    description text DEFAULT ''::text NOT NULL,
    reference text DEFAULT ''::text NOT NULL,
    builtin boolean DEFAULT false NOT NULL,
    created_by text NOT NULL,
    updated_by text NOT NULL,
    created_at timestamp with time zone DEFAULT now() NOT NULL,
    updated_at timestamp with time zone DEFAULT now() NOT NULL,
    CONSTRAINT harness_images_pkey PRIMARY KEY (id),
    CONSTRAINT harness_images_name_check CHECK (((char_length(name) >= 1) AND (char_length(name) <= 64))),
    CONSTRAINT harness_images_description_check CHECK ((char_length(description) <= 500)),
    -- The builtin row has no stored reference; every other row is a digest.
    CONSTRAINT harness_images_reference_check CHECK ((
        (builtin AND reference = ''::text) OR
        ((NOT builtin) AND reference ~ '@sha256:[a-f0-9]{64}$' AND char_length(reference) <= 255))),
    CONSTRAINT harness_images_created_by_check CHECK ((created_by <> ''::text)),
    CONSTRAINT harness_images_updated_by_check CHECK ((updated_by <> ''::text)),
    CONSTRAINT harness_images_name_unique UNIQUE (name)
);

-- At most one builtin row.
CREATE UNIQUE INDEX harness_images_one_builtin ON harness_images (builtin) WHERE builtin;

-- The stock harness, under a fixed id (server.StockImageID).
INSERT INTO harness_images (id, name, description, builtin, created_by, updated_by)
VALUES ('00000000-0000-4000-8000-000000000001', 'stock',
        'The stock harness image the deploy sets (HUDDLE_LAB_CLAUDE_IMAGE).', true, 'system', 'system');

-- The images a project allows, and which one is its default. A project
-- always has exactly one default once it has any row: the API refuses to
-- remove the default and moves the flag in one transaction. A catalog image
-- some project allows cannot be deleted (RESTRICT): the Admin sees a 409.
-- Removing a row affects new conversations only.
CREATE TABLE project_images (
    project_id uuid NOT NULL,
    image_id uuid NOT NULL,
    is_default boolean DEFAULT false NOT NULL,
    created_by text NOT NULL,
    created_at timestamp with time zone DEFAULT now() NOT NULL,
    CONSTRAINT project_images_pkey PRIMARY KEY (project_id, image_id),
    CONSTRAINT project_images_project_fkey FOREIGN KEY (project_id) REFERENCES projects(id) ON DELETE CASCADE,
    CONSTRAINT project_images_image_fkey FOREIGN KEY (image_id) REFERENCES harness_images(id) ON DELETE RESTRICT,
    CONSTRAINT project_images_created_by_check CHECK ((created_by <> ''::text))
);

CREATE UNIQUE INDEX project_images_one_default ON project_images (project_id) WHERE is_default;
CREATE INDEX project_images_image_idx ON project_images (image_id);

-- Every existing project allows the stock image, as its default. New
-- projects get the same row from CreateProject (db/query/projects.sql).
INSERT INTO project_images (project_id, image_id, is_default, created_by)
SELECT id, '00000000-0000-4000-8000-000000000001', true, 'system' FROM projects;

-- One row per change to the catalog (kind image: create, patch, delete).
-- Instance-level, so no project or organization; kept when the image goes.
-- subject is the image's name and id, detail what changed (a reference is
-- not secret).
CREATE TABLE instance_audit_events (
    id uuid NOT NULL,
    actor text NOT NULL,
    kind text NOT NULL,
    action text NOT NULL,
    subject text NOT NULL,
    detail text DEFAULT ''::text NOT NULL,
    at timestamp with time zone DEFAULT now() NOT NULL,
    CONSTRAINT instance_audit_events_pkey PRIMARY KEY (id),
    CONSTRAINT instance_audit_events_actor_check CHECK ((actor <> ''::text)),
    CONSTRAINT instance_audit_events_kind_check CHECK ((kind = ANY (ARRAY['image'::text]))),
    CONSTRAINT instance_audit_events_action_check CHECK ((action = ANY (ARRAY['create'::text, 'patch'::text, 'delete'::text]))),
    CONSTRAINT instance_audit_events_subject_check CHECK (((char_length(subject) >= 1) AND (char_length(subject) <= 200))),
    CONSTRAINT instance_audit_events_detail_check CHECK ((char_length(detail) <= 1000))
);

CREATE INDEX instance_audit_events_kind_at_idx ON instance_audit_events (kind, at DESC, id DESC);

-- A project's image changes join its audit: kind image, action enable
-- (allowed), disable (removed) or default (made the default).
ALTER TABLE project_audit_events DROP CONSTRAINT project_audit_events_kind_check;
ALTER TABLE project_audit_events ADD CONSTRAINT project_audit_events_kind_check
    CHECK ((kind = ANY (ARRAY['secret'::text, 'egress'::text, 'image'::text])));
ALTER TABLE project_audit_events DROP CONSTRAINT project_audit_events_action_check;
ALTER TABLE project_audit_events ADD CONSTRAINT project_audit_events_action_check
    CHECK ((action = ANY (ARRAY['set'::text, 'replace'::text, 'delete'::text, 'enable'::text, 'disable'::text, 'default'::text])));

-- +goose Down

DELETE FROM project_audit_events WHERE kind = 'image';
ALTER TABLE project_audit_events DROP CONSTRAINT project_audit_events_action_check;
ALTER TABLE project_audit_events ADD CONSTRAINT project_audit_events_action_check
    CHECK ((action = ANY (ARRAY['set'::text, 'replace'::text, 'delete'::text, 'enable'::text, 'disable'::text])));
ALTER TABLE project_audit_events DROP CONSTRAINT project_audit_events_kind_check;
ALTER TABLE project_audit_events ADD CONSTRAINT project_audit_events_kind_check
    CHECK ((kind = ANY (ARRAY['secret'::text, 'egress'::text])));
DROP TABLE instance_audit_events;
DROP TABLE project_images;
DROP TABLE harness_images;
