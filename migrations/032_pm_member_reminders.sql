CREATE TABLE IF NOT EXISTS pm_reminder_policies (
 project_id VARCHAR(64) PRIMARY KEY, enabled BOOLEAN NOT NULL, reviewer CHAR(36) NOT NULL,
 evidence VARCHAR(255) NOT NULL, updated_at DATETIME(3) NOT NULL
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_bin;
CREATE TABLE IF NOT EXISTS pm_member_reminders (
 id CHAR(64) PRIMARY KEY, project_id VARCHAR(64) NOT NULL, recipient CHAR(36) NOT NULL,
 issue_id VARCHAR(64) NOT NULL, context_id CHAR(36) NOT NULL, old_ref CHAR(36) NOT NULL,
 new_ref CHAR(36) NOT NULL, state VARCHAR(16) NOT NULL, event_id CHAR(36) NOT NULL,
 created_at DATETIME(3) NOT NULL, delivered_at DATETIME(3) NULL,
 INDEX pm_recipient_inbox(project_id,recipient,state,created_at)
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_bin;
