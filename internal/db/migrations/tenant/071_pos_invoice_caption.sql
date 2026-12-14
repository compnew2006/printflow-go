-- POS sale statement (بيان): the short caption the cashier types at
-- checkout (EgyPrint gap audit 2026-12-14), stored on the invoice
-- itself so invoice lists and the shift detail can show what the
-- sale was for. Empty (the default, and every pre-existing row)
-- means no statement. The length CHECK mirrors the store
-- validation (80 characters) as a second line of defence; SQLite
-- length() counts characters for TEXT.
ALTER TABLE invoices ADD COLUMN caption TEXT NOT NULL DEFAULT ''
    CHECK (length(caption) <= 80);
