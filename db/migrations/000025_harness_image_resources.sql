-- +goose Up

-- IMM-2619: optional per-image pod resources. A harness image may carry its
-- own memory limit, memory request and cpu limit (Kubernetes quantities,
-- checked by the API against runtime.Resources.Check); NULL keeps the kube
-- driver's default for that field (2 CPU and 2Gi limits, 250m and 512Mi
-- requests), so existing images change nothing.
ALTER TABLE harness_images ADD COLUMN memory_limit text;
ALTER TABLE harness_images ADD COLUMN memory_request text;
ALTER TABLE harness_images ADD COLUMN cpu_limit text;
ALTER TABLE harness_images ADD CONSTRAINT harness_images_resources_check
    CHECK ((char_length(memory_limit) <= 32 AND char_length(memory_request) <= 32 AND char_length(cpu_limit) <= 32));

-- +goose Down

ALTER TABLE harness_images DROP CONSTRAINT harness_images_resources_check;
ALTER TABLE harness_images DROP COLUMN cpu_limit;
ALTER TABLE harness_images DROP COLUMN memory_request;
ALTER TABLE harness_images DROP COLUMN memory_limit;
