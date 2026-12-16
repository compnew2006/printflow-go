-- Recompute phone_norm/whatsapp_norm with Go-exact rules (Instinct
-- #243/#244 caveats). Migration 079's backfill stripped '+' anywhere,
-- so a stored '0100+1234567' was normalised even though
-- NormalizeEgyptianMobile -- the source of truth for every maintained
-- write -- rejects a '+' after the first digit; 079 also missed
-- numbers padded with tab/NBSP whitespace, which Go's TrimSpace
-- accepts. 079 is already applied on real shops, so this migration
-- recomputes both norm columns from the stored phone/whatsapp with
-- exactly NormalizeEgyptianMobile's rules, in steps:
--   1. TrimSpace: strip Go's unicode.IsSpace set from both ends
--      (tab/newline/VT/FF/CR/space, NEL, NBSP, Ogham space, the
--      U+2000..U+200A spaces, line/paragraph separators, narrow
--      NBSP, medium mathematical space, ideographic space).
--   2. Arabic-Indic and Eastern Arabic digits to Latin; strip the
--      separators space/-/(/) wherever they appear. '+' is kept.
--   3. Reject (norm '') if anything but digits and '+' remains --
--      letters, dots, internal tabs, other digit scripts -- or if a
--      '+' appears after the first digit. An embedded NUL is rejected
--      explicitly via instr(..., char(0)): SQLite's GLOB and length()
--      stop at a NUL, so '01001234567' || char(0) || 'junk' would
--      otherwise pass every later check on its valid prefix, while
--      Go rejects the NUL. A '+' before any digit is
--      allowed, however many, separators notwithstanding: that is
--      Go's `c == '+' && digits.Len() == 0` exactly.
--   4. Strip the surviving leading '+' characters.
--   5. 0020 prefix to 0; bare 20 prefix to 0 only at length 12.
--   6. Keep only 01[0125] + 8 digits; anything else is ''.

UPDATE customers SET
    phone_norm = trim(coalesce(phone, ''), char(9, 10, 11, 12, 13, 32, 133, 160, 5760, 8192, 8193, 8194, 8195, 8196, 8197, 8198, 8199, 8200, 8201, 8202, 8232, 8233, 8239, 8287, 12288)),
    whatsapp_norm = trim(coalesce(whatsapp, ''), char(9, 10, 11, 12, 13, 32, 133, 160, 5760, 8192, 8193, 8194, 8195, 8196, 8197, 8198, 8199, 8200, 8201, 8202, 8232, 8233, 8239, 8287, 12288));
UPDATE customers SET
    phone_norm = replace(replace(replace(replace(replace(replace(replace(replace(replace(replace(replace(replace(replace(replace(replace(replace(replace(replace(replace(replace(replace(replace(replace(replace(phone_norm, '٠', '0'), '۰', '0'), '١', '1'), '۱', '1'), '٢', '2'), '۲', '2'), '٣', '3'), '۳', '3'), '٤', '4'), '۴', '4'), '٥', '5'), '۵', '5'), '٦', '6'), '۶', '6'), '٧', '7'), '۷', '7'), '٨', '8'), '۸', '8'), '٩', '9'), '۹', '9'), ' ', ''), '-', ''), '(', ''), ')', ''),
    whatsapp_norm = replace(replace(replace(replace(replace(replace(replace(replace(replace(replace(replace(replace(replace(replace(replace(replace(replace(replace(replace(replace(replace(replace(replace(replace(whatsapp_norm, '٠', '0'), '۰', '0'), '١', '1'), '۱', '1'), '٢', '2'), '۲', '2'), '٣', '3'), '۳', '3'), '٤', '4'), '۴', '4'), '٥', '5'), '۵', '5'), '٦', '6'), '۶', '6'), '٧', '7'), '۷', '7'), '٨', '8'), '۸', '8'), '٩', '9'), '۹', '9'), ' ', ''), '-', ''), '(', ''), ')', '');
UPDATE customers SET
    phone_norm = CASE WHEN phone_norm GLOB '*[^0-9+]*' OR phone_norm GLOB '*[0-9]*+*'
            OR instr(phone_norm, char(0)) > 0
        THEN '' ELSE phone_norm END,
    whatsapp_norm = CASE WHEN whatsapp_norm GLOB '*[^0-9+]*' OR whatsapp_norm GLOB '*[0-9]*+*'
            OR instr(whatsapp_norm, char(0)) > 0
        THEN '' ELSE whatsapp_norm END;
UPDATE customers SET
    phone_norm = replace(phone_norm, '+', ''),
    whatsapp_norm = replace(whatsapp_norm, '+', '');
UPDATE customers SET
    phone_norm = CASE
        WHEN phone_norm LIKE '0020%' THEN '0' || substr(phone_norm, 5)
        WHEN length(phone_norm) = 12 AND phone_norm LIKE '20%' THEN '0' || substr(phone_norm, 3)
        ELSE phone_norm END,
    whatsapp_norm = CASE
        WHEN whatsapp_norm LIKE '0020%' THEN '0' || substr(whatsapp_norm, 5)
        WHEN length(whatsapp_norm) = 12 AND whatsapp_norm LIKE '20%' THEN '0' || substr(whatsapp_norm, 3)
        ELSE whatsapp_norm END;
UPDATE customers SET
    phone_norm = CASE WHEN phone_norm GLOB '01[0125][0-9][0-9][0-9][0-9][0-9][0-9][0-9][0-9]'
        THEN phone_norm ELSE '' END,
    whatsapp_norm = CASE WHEN whatsapp_norm GLOB '01[0125][0-9][0-9][0-9][0-9][0-9][0-9][0-9][0-9]'
        THEN whatsapp_norm ELSE '' END;
