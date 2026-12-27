ALTER TABLE workbench_coordination_watches
    ADD COLUMN series_id VARCHAR(36) NULL,
    ADD COLUMN review_focus VARCHAR(32) NULL,
    ADD COLUMN remaining INT NULL,
    ADD INDEX idx_workbench_coordination_watches_series_id (series_id);
