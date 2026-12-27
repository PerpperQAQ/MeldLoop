-- LFP-04 additive schema for confirmed rules, task inputs and immutable plans.
CREATE TABLE IF NOT EXISTS pm_rule_versions (
 id CHAR(36) PRIMARY KEY, project_id VARCHAR(64) NOT NULL, scope_id VARCHAR(64) NOT NULL,
 name VARCHAR(128) NOT NULL, body TEXT NOT NULL, previous_id CHAR(36) NOT NULL,
 version BIGINT UNSIGNED NOT NULL, state VARCHAR(16) NOT NULL,
 author_id CHAR(36) NOT NULL, confirmed_by CHAR(36) NOT NULL,
 created_at DATETIME(3) NOT NULL, INDEX pm_rule_lookup(project_id,scope_id,state,name)
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_bin;
CREATE TABLE IF NOT EXISTS pm_task_briefs (
 issue_id VARCHAR(64) PRIMARY KEY, acceptance TEXT NOT NULL, source_refs TEXT NOT NULL
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_bin;
CREATE TABLE IF NOT EXISTS pm_task_contexts (
 id CHAR(36) PRIMARY KEY, project_id VARCHAR(64) NOT NULL, issue_id VARCHAR(64) NOT NULL,
 input_hash CHAR(64) NOT NULL, payload MEDIUMTEXT NOT NULL, created_at DATETIME(3) NOT NULL,
 INDEX pm_context_issue(issue_id,created_at)
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_bin;
