CREATE TABLE IF NOT EXISTS pm_impact_decisions (
 id CHAR(36) PRIMARY KEY, project_id VARCHAR(64) NOT NULL, check_id CHAR(64) NOT NULL UNIQUE,
 revision BIGINT UNSIGNED NOT NULL, target_ref CHAR(36) NOT NULL, human_actor CHAR(36) NOT NULL,
 instruction TEXT NOT NULL, created_at DATETIME(3) NOT NULL, INDEX pm_impact_project(project_id)
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_bin;
CREATE TABLE IF NOT EXISTS pm_impact_items (
 id CHAR(36) PRIMARY KEY, decision_id CHAR(36) NOT NULL, issue_id VARCHAR(64) NOT NULL,
 owner CHAR(36) NOT NULL, required_check VARCHAR(128) NOT NULL, state VARCHAR(32) NOT NULL,
 change_ref VARCHAR(64) NOT NULL, change_receipt TEXT NOT NULL, validation_receipt TEXT NOT NULL,
 waiver_reason TEXT NOT NULL, waiver_review TEXT NOT NULL, reviewer VARCHAR(36) NOT NULL,
 UNIQUE KEY pm_one_item(decision_id,issue_id), INDEX pm_impact_task(issue_id,decision_id)
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_bin;
