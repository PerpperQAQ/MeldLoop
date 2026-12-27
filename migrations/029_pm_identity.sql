-- LFP-01 reviewed, additive schema. Explicit operator invocation only.
-- No legacy data is modified and no fixtures/credentials are seeded.
CREATE TABLE IF NOT EXISTS pm_subjects (
 id CHAR(36) CHARACTER SET ascii COLLATE ascii_bin PRIMARY KEY,
 identity_hash CHAR(64) CHARACTER SET ascii COLLATE ascii_bin NOT NULL UNIQUE,
 issuer VARCHAR(512) NOT NULL, sub VARCHAR(255) NOT NULL,
 display_name VARCHAR(255), created_at DATETIME(3) NOT NULL
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_unicode_ci;
CREATE TABLE IF NOT EXISTS pm_projects (
 project_id VARCHAR(64) PRIMARY KEY, revision BIGINT UNSIGNED NOT NULL,
 auth_revision BIGINT UNSIGNED NOT NULL
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_unicode_ci;
CREATE TABLE IF NOT EXISTS pm_task_profiles (
 issue_id VARCHAR(64) PRIMARY KEY, project_id VARCHAR(64) NOT NULL,
 session_id VARCHAR(64) NOT NULL UNIQUE, output TEXT,
 INDEX (project_id)
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_unicode_ci;
CREATE TABLE IF NOT EXISTS pm_grants (
 id CHAR(36) CHARACTER SET ascii COLLATE ascii_bin PRIMARY KEY,
 project_id VARCHAR(64) NOT NULL,
 subject_id CHAR(36) CHARACTER SET ascii COLLATE ascii_bin NOT NULL,
 resource VARCHAR(64) NOT NULL, capability VARCHAR(64) NOT NULL,
 binding_hash CHAR(64) CHARACTER SET ascii COLLATE ascii_bin NOT NULL UNIQUE,
 state VARCHAR(32) NOT NULL, expires_at DATETIME(3), updated_at DATETIME(3) NOT NULL,
 INDEX (project_id), INDEX (subject_id)
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_unicode_ci;
CREATE TABLE IF NOT EXISTS pm_history_requests (
 id CHAR(36) CHARACTER SET ascii COLLATE ascii_bin PRIMARY KEY,
 project_id VARCHAR(64) NOT NULL, issue_id VARCHAR(64) NOT NULL,
 subject_id CHAR(36) CHARACTER SET ascii COLLATE ascii_bin NOT NULL,
 binding_hash CHAR(64) CHARACTER SET ascii COLLATE ascii_bin NOT NULL UNIQUE,
 state VARCHAR(32) NOT NULL, created_at DATETIME(3) NOT NULL, INDEX (project_id)
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_unicode_ci;
CREATE TABLE IF NOT EXISTS pm_connections (
 id CHAR(36) CHARACTER SET ascii COLLATE ascii_bin PRIMARY KEY,
 project_id VARCHAR(64) NOT NULL,
 owner_id CHAR(36) CHARACTER SET ascii COLLATE ascii_bin NOT NULL,
 name VARCHAR(128) NOT NULL, kind VARCHAR(32) NOT NULL,
 credential_ref VARCHAR(255) NOT NULL, state VARCHAR(32) NOT NULL, INDEX (project_id)
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_unicode_ci;
CREATE TABLE IF NOT EXISTS pm_operations (
 id CHAR(36) CHARACTER SET ascii COLLATE ascii_bin PRIMARY KEY,
 project_id VARCHAR(64) NOT NULL,
 subject_id CHAR(36) CHARACTER SET ascii COLLATE ascii_bin NOT NULL,
 action VARCHAR(64) NOT NULL, resource VARCHAR(64) NOT NULL,
 read_capability VARCHAR(64) NOT NULL,
 scope_hash CHAR(64) CHARACTER SET ascii COLLATE ascii_bin NOT NULL,
 idempotency_key VARCHAR(128) CHARACTER SET ascii COLLATE ascii_bin NOT NULL,
 request_hash CHAR(64) CHARACTER SET ascii COLLATE ascii_bin NOT NULL,
 result_id VARCHAR(64) NOT NULL, revision BIGINT UNSIGNED NOT NULL,
 state VARCHAR(32) NOT NULL, created_at DATETIME(3) NOT NULL,
 UNIQUE KEY pm_operation_key (scope_hash,idempotency_key), INDEX (project_id)
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_unicode_ci;
CREATE TABLE IF NOT EXISTS pm_audits (
 id CHAR(36) CHARACTER SET ascii COLLATE ascii_bin PRIMARY KEY,
 operation_id CHAR(36) CHARACTER SET ascii COLLATE ascii_bin NOT NULL UNIQUE,
 project_id VARCHAR(64) NOT NULL,
 subject_id CHAR(36) CHARACTER SET ascii COLLATE ascii_bin NOT NULL,
 action VARCHAR(64) NOT NULL, created_at DATETIME(3) NOT NULL, INDEX (project_id)
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_unicode_ci;
CREATE TABLE IF NOT EXISTS pm_outbox (
 id CHAR(36) CHARACTER SET ascii COLLATE ascii_bin PRIMARY KEY,
 operation_id CHAR(36) CHARACTER SET ascii COLLATE ascii_bin NOT NULL UNIQUE,
 project_id VARCHAR(64) NOT NULL, kind VARCHAR(64) NOT NULL,
 auth_revision BIGINT UNSIGNED NOT NULL, created_at DATETIME(3) NOT NULL,
 INDEX (project_id)
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_unicode_ci;
CREATE TABLE IF NOT EXISTS pm_admissions (
 id CHAR(36) CHARACTER SET ascii COLLATE ascii_bin PRIMARY KEY,
 project_id VARCHAR(64) NOT NULL, issue_id VARCHAR(64) NOT NULL,
 subject_id CHAR(36) CHARACTER SET ascii COLLATE ascii_bin NOT NULL,
 connection_id CHAR(36) CHARACTER SET ascii COLLATE ascii_bin NOT NULL,
 auth_revision BIGINT UNSIGNED NOT NULL, generation BIGINT UNSIGNED NOT NULL,
 state VARCHAR(32) NOT NULL, updated_at DATETIME(3) NOT NULL,
 INDEX (project_id), INDEX (issue_id)
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_unicode_ci;

CREATE TABLE IF NOT EXISTS pm_catalogs (
 id VARCHAR(64) PRIMARY KEY, revision BIGINT UNSIGNED NOT NULL
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_unicode_ci;
-- A structural CAS root, not an identity/business fixture.
INSERT IGNORE INTO pm_catalogs (id,revision) VALUES ('workspace',0);
