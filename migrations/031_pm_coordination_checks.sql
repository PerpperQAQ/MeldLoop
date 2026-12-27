CREATE TABLE IF NOT EXISTS pm_coordination_checks (
 id CHAR(64) PRIMARY KEY, project_id VARCHAR(64) NOT NULL, event_id CHAR(36) NOT NULL,
 trigger_kind VARCHAR(32) NOT NULL, left_issue VARCHAR(64) NOT NULL, right_issue VARCHAR(64) NOT NULL,
 left_ref CHAR(36) NOT NULL, right_ref CHAR(36) NOT NULL, revision BIGINT UNSIGNED NOT NULL,
 comparison TEXT NOT NULL, created_at DATETIME(3) NOT NULL,
 batch_id VARCHAR(64) NOT NULL DEFAULT '', model_state VARCHAR(24) NOT NULL DEFAULT '',
 connection_id CHAR(36) NOT NULL DEFAULT '', receipt TEXT, model_output TEXT,
 INDEX pm_check_left(project_id,left_issue,revision), INDEX pm_check_right(project_id,right_issue,revision),
 INDEX pm_check_batch(project_id,batch_id,model_state)
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_bin;
