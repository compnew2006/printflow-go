ALTER TABLE user_prefs ADD COLUMN theme TEXT NOT NULL DEFAULT 'light' CHECK (theme IN ('light','dark'));
ALTER TABLE user_prefs ADD COLUMN favorites TEXT NOT NULL DEFAULT '';
