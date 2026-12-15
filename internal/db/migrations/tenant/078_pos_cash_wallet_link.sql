-- POS cash sale must reach the treasury (walkthrough defect
-- 2026-12-15): the seeded «كاش» method (migration 039) had no
-- wallet linked, so a cash sale wrote no treasury movement, the
-- page never warned, and adding a linked «كاش» was refused as a
-- duplicate name. Link every unlinked cash-kind method to the
-- earliest wallet of its own branch. A branch with no wallet yet
-- gets the default «خزنة الكاشير» created and linked by
-- EnsurePOSDefaults on first POS use (creating it here would make
-- a fresh tenant DB look non-empty to the demo seeder).
-- Card/transfer methods stay as the owner set them — the POS page
-- now warns while any method is unlinked and settings can
-- re-link any method.
UPDATE pos_payment_methods
SET wallet_id = (SELECT MIN(w.id) FROM wallets w
                 WHERE w.branch_id = pos_payment_methods.branch_id)
WHERE kind = 'cash' AND wallet_id IS NULL
  AND EXISTS (SELECT 1 FROM wallets w
              WHERE w.branch_id = pos_payment_methods.branch_id);
