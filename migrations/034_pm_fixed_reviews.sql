CREATE TABLE IF NOT EXISTS pm_fixed_reviews (
 id CHAR(64) PRIMARY KEY, project_id CHAR(36) NOT NULL, decision_id CHAR(36) NOT NULL,
 revision BIGINT UNSIGNED NOT NULL, created_by CHAR(36) NOT NULL, created_at DATETIME(3) NOT NULL,
 INDEX pm_review_current (decision_id, revision), FOREIGN KEY (decision_id) REFERENCES pm_impact_decisions(id)
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_bin;
CREATE TABLE IF NOT EXISTS pm_review_actions (
 id CHAR(36) PRIMARY KEY, bundle_id CHAR(64) NOT NULL, kind VARCHAR(24) NOT NULL, state VARCHAR(32) NOT NULL,
 actor CHAR(36) NOT NULL, revision BIGINT UNSIGNED NOT NULL, evidence_ref CHAR(64) NOT NULL, target VARCHAR(255) NOT NULL, receipt TEXT NOT NULL, signature VARCHAR(128) NOT NULL,
 created_at DATETIME(3) NOT NULL, UNIQUE KEY pm_review_rev (bundle_id,revision),
 FOREIGN KEY (bundle_id) REFERENCES pm_fixed_reviews(id)
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_bin;
