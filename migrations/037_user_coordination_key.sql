ALTER TABLE user_configs ADD COLUMN coordination_key_sealed TEXT NULL;
ALTER TABLE workbench_coordination_watches ADD COLUMN personal_credential BOOLEAN NOT NULL DEFAULT FALSE;
