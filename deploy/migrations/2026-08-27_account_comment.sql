-- Add optional admin-visible comment on accounts.
-- Safe to skip if column already exists (duplicate column error).
ALTER TABLE accounts
  ADD COLUMN comment VARCHAR(512) NOT NULL DEFAULT ''
    COMMENT 'optional note visible to all admins in branch'
    AFTER subscriber_quota;
