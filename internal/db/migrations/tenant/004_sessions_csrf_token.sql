-- Per-session CSRF token for the logout form (Task 6 fix round 1).
-- Generated at session creation and stored raw: it is not a bearer
-- credential on its own (it only pairs with the session cookie), and
-- the logout form must render the same value, so hashing would make it
-- unreadable. Sessions created before this migration have an empty
-- token, which never validates — their logout form simply 403s until
-- the user logs in again (sessions last 12h at most).
ALTER TABLE sessions ADD COLUMN csrf_token TEXT NOT NULL DEFAULT '';
