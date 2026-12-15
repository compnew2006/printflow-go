-- Primary colour (owner order 2026-12-15): the tenant's brand
-- colour, chosen in /settings/appearance (preset palette or custom
-- hex), stored on the org_settings singleton next to theme_default
-- (migration 073). Default is the PrintFlow green the design tokens
-- already use, so existing tenants see no change. The value is a
-- normalised #rrggbb hex; the store validates format + WCAG AA
-- contrast against white button text before saving, and the CHECK
-- is the backstop against a hand-edited row.
ALTER TABLE org_settings ADD COLUMN primary_color TEXT NOT NULL DEFAULT '#0b6e4f'
    CHECK (length(primary_color) = 7 AND primary_color LIKE '#______');
