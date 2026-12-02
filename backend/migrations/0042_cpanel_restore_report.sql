ALTER TABLE cpanel_imports ADD COLUMN restore_report TEXT NOT NULL DEFAULT '[]';
ALTER TABLE managed_database_users ADD COLUMN credentials_reset_required BOOLEAN NOT NULL DEFAULT FALSE;
ALTER TABLE mailcow_mailboxes ADD COLUMN credentials_reset_required BOOLEAN NOT NULL DEFAULT FALSE;
