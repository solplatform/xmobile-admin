-- xmobile-admin MySQL schema (subscribers + admin tree). UTC timestamps.
-- Flexisip SOCI reads password + algorithm for Digest REGISTER.

CREATE DATABASE IF NOT EXISTS xmobile_sip
  CHARACTER SET utf8mb4 COLLATE utf8mb4_unicode_ci;

USE xmobile_sip;

-- One SIP identity (login@domain). Branch ownership via owner_id.
-- role=admin → may manage own branch; role=subscriber → SIP only.
-- can_create_admins: may create child admins.
-- can_grant_admin_create: may set can_create_admins on child admins (delegate “super” grant).
CREATE TABLE IF NOT EXISTS accounts (
  id BIGINT UNSIGNED NOT NULL AUTO_INCREMENT,
  domain VARCHAR(253) NOT NULL,
  login VARCHAR(128) NOT NULL,
  password VARCHAR(128) NOT NULL COMMENT 'HA1 hex for MD5 Digest, or CLRTXT if algorithm=CLRTXT',
  algorithm VARCHAR(16) NOT NULL DEFAULT 'MD5' COMMENT 'CLRTXT | MD5 | SHA-256',
  role ENUM('subscriber','admin') NOT NULL DEFAULT 'subscriber',
  owner_id BIGINT UNSIGNED NULL COMMENT 'branch owner (parent admin); NULL = root',
  can_create_admins TINYINT(1) NOT NULL DEFAULT 0,
  can_grant_admin_create TINYINT(1) NOT NULL DEFAULT 0,
  subscriber_quota INT UNSIGNED NULL COMMENT 'NULL = unlimited; subtree + remaining child admin capacity',
  comment VARCHAR(512) NOT NULL DEFAULT '' COMMENT 'optional note visible to all admins in branch',
  activated TINYINT(1) NOT NULL DEFAULT 1,
  deleted_at DATETIME(3) NULL COMMENT 'UTC soft-delete; SOCI ignores deleted',
  created_at DATETIME(3) NOT NULL DEFAULT CURRENT_TIMESTAMP(3),
  updated_at DATETIME(3) NOT NULL DEFAULT CURRENT_TIMESTAMP(3) ON UPDATE CURRENT_TIMESTAMP(3),
  PRIMARY KEY (id),
  UNIQUE KEY uq_login_domain (login, domain),
  KEY idx_owner (owner_id),
  KEY idx_domain_role (domain, role),
  CONSTRAINT fk_accounts_owner FOREIGN KEY (owner_id) REFERENCES accounts(id)
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_unicode_ci;

CREATE TABLE IF NOT EXISTS admin_sessions (
  token CHAR(64) NOT NULL,
  account_id BIGINT UNSIGNED NOT NULL,
  expires_at DATETIME(3) NOT NULL COMMENT 'UTC',
  created_at DATETIME(3) NOT NULL DEFAULT CURRENT_TIMESTAMP(3),
  PRIMARY KEY (token),
  KEY idx_account (account_id),
  KEY idx_expires (expires_at),
  CONSTRAINT fk_sessions_account FOREIGN KEY (account_id) REFERENCES accounts(id) ON DELETE CASCADE
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_unicode_ci;
