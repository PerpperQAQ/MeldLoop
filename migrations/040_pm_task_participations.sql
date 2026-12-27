CREATE TABLE IF NOT EXISTS pm_task_participations (
 project_id VARCHAR(64) NOT NULL, issue_id VARCHAR(64) NOT NULL, member VARCHAR(64) NOT NULL,
 PRIMARY KEY(project_id,issue_id,member), INDEX(member,project_id)
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4;
