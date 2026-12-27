CREATE TABLE IF NOT EXISTS workbench_coordination_watches (
    id VARCHAR(36) PRIMARY KEY,
    project_id VARCHAR(64) NOT NULL,
    reviewer BIGINT NOT NULL,
    left_issue VARCHAR(64) NOT NULL,
    right_issue VARCHAR(64) NOT NULL,
    baseline VARCHAR(64) NOT NULL,
    source_digest VARCHAR(64),
    sources JSON,
    state VARCHAR(32) NOT NULL,
    result JSON,
    receipt JSON,
    decision JSON,
    created_at DATETIME(3),
    updated_at DATETIME(3),
    INDEX idx_workbench_coordination_watches_project_id(project_id),
    INDEX idx_workbench_coordination_watches_state(state)
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4;
