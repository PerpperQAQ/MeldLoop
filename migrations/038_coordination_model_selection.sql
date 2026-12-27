ALTER TABLE user_configs
    ADD COLUMN coordination_provider VARCHAR(32) NULL,
    ADD COLUMN coordination_model VARCHAR(192) NULL;
ALTER TABLE workbench_coordination_watches
    ADD COLUMN model_provider VARCHAR(32) NULL,
    ADD COLUMN requested_model VARCHAR(192) NULL;
