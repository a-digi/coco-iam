/***Statement***/
ALTER TABLE admin_user_mfa ADD COLUMN last_used_step INTEGER NOT NULL DEFAULT 0;
