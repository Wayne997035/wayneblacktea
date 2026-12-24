-- 000099_attention_mutes.down.sql (SQLite twin)
-- Drops only the dismissed-notice table (F1224-450). Without this file 000099
-- could not be rolled back.
DROP TABLE IF EXISTS attention_mutes;
