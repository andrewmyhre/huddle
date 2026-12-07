-- +goose Up

-- IMM-3091: the catalog harness images are built in huddle-containers now, and
-- those images hold no harness. Only a toolbox image (IMM-3087, migration
-- 000111) gets the harness injected by an init container at launch, so each of
-- the four catalog images must be a toolbox, or its sessions start with no
-- harness.
--
-- Match on the name, not on image_type: 000110 renamed each typed entry to
-- <registry>/huddle-go-harness-<type>:main, and the API's startup clears
-- image_type once it has copied the deploy digest into the reference. The stock
-- image (builtin) keeps its baked-in harness and is never touched.
UPDATE harness_images
SET toolbox = true
WHERE NOT builtin
  AND name ~ '/huddle-go-harness-(browser|coding|media|ops):main$';

-- +goose Down

-- The same rows go back to a baked-in harness.
UPDATE harness_images
SET toolbox = false
WHERE NOT builtin
  AND name ~ '/huddle-go-harness-(browser|coding|media|ops):main$';
