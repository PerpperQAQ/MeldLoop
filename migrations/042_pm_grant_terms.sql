CREATE TABLE IF NOT EXISTS pm_grant_terms (
 event_id VARCHAR(64) PRIMARY KEY, binding_id VARCHAR(64) NOT NULL, expires_at DATETIME(3),
 INDEX(binding_id)
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4;
