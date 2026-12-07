-- +goose Up

-- IMM-3094: the most a profile or a workflow step may raise a pod's resources
-- to, set by the global Admin on the install_settings row (the install default
-- provider and permission mode live there too). Each is a Kubernetes quantity
-- ("6Gi", "3"); NULL sets no ceiling for that field, and then an override may
-- not go above the launch image's own value. The server checks the quantities
-- (runtime.Resources.Check); the length check is only a backstop.
ALTER TABLE install_settings ADD COLUMN resource_ceiling_memory_limit text;
ALTER TABLE install_settings ADD COLUMN resource_ceiling_memory_request text;
ALTER TABLE install_settings ADD COLUMN resource_ceiling_cpu_limit text;
ALTER TABLE install_settings ADD CONSTRAINT install_settings_resource_ceiling_check
    CHECK ((char_length(resource_ceiling_memory_limit) <= 32 AND char_length(resource_ceiling_memory_request) <= 32 AND char_length(resource_ceiling_cpu_limit) <= 32));

-- +goose Down
ALTER TABLE install_settings DROP CONSTRAINT install_settings_resource_ceiling_check;
ALTER TABLE install_settings DROP COLUMN resource_ceiling_cpu_limit;
ALTER TABLE install_settings DROP COLUMN resource_ceiling_memory_request;
ALTER TABLE install_settings DROP COLUMN resource_ceiling_memory_limit;
