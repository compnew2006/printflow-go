package store_test

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"sync"
	"testing"
	"time"

	"printflow-go/internal/limits"
	"printflow-go/internal/money"
	"printflow-go/internal/portal"
	"printflow-go/internal/store"
)

func sfStore(t *testing.T, lim limits.Limits) (*store.Store, *sql.DB) {
	t.Helper()
	tenantDB := openTenantDB(t)
	if lim.MaxCustomers == 0 {
		lim.MaxCustomers = 500
	}
	if lim.MaxInvoicesMonth == 0 {
		lim.MaxInvoicesMonth = 500
	}
	if lim.MaxWorkOrdersMonth == 0 {
		lim.MaxWorkOrdersMonth = 500
	}
	if lim.MaxBranches == 0 {
		lim.MaxBranches = 3
	}
	return store.NewStore(tenantDB, lim), tenantDB
}

func sfInput(name, phone string) store.StorefrontInput {
	return store.StorefrontInput{
		Name: name, Phone: phone, BranchID: 1,
		WorkType: store.StorefrontWorkTypes[0], Description: "فلاير",
		Qty: 100, NeededBy: "2099-01-10",
	}
}

// TestStorefrontScopedTokenAttackerWithVictimPhone is the P0
// regression: knowing only a victim's phone number, a public submit
// must NOT yield a portal credential for the victim, must NOT revoke
// the victim's real portal link, and the issued token must see/decide
// only its own request (quote + proof), never the victim's history.
func TestStorefrontScopedTokenAttackerWithVictimPhone(t *testing.T) {
	s, tenantDB := sfStore(t, limits.Limits{})
	ctx := context.Background()
	sc := store.BranchScope{BranchID: 1}

	victim, err := s.AddCustomer(ctx, store.Customer{Name: "الضحية", Phone: "01012345678"})
	if err != nil {
		t.Fatal(err)
	}
	// Victim history: a finalised invoice + a saved quotation.
	inv, err := s.CreateDraft(ctx, 1, 1)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.AddLine(ctx, inv.ID, store.LineInput{Label: "شغل قديم", Qty: 1, UnitPrice: 50000}); err != nil {
		t.Fatal(err)
	}
	if err := s.SetInvoiceCustomer(ctx, inv.ID, victim.ID, 1); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Finalise(ctx, inv.ID, 1); err != nil {
		t.Fatal(err)
	}
	if _, err := s.AddQuotation(ctx, store.Quotation{
		CustomerID: victim.ID, Total: 77700, ValidUntil: "2099-01-01", BranchID: 1, CreatedBy: 1,
	}); err != nil {
		t.Fatal(err)
	}
	realRaw, _, err := s.IssuePortalToken(ctx, victim.ID, 0, 1, 1)
	if err != nil {
		t.Fatal(err)
	}

	// Attacker submits with the victim's phone.
	req, cust, raw, err := s.CreateStorefrontRequest(ctx, sfInput("مهاجم", "01012345678"))
	if err != nil {
		t.Fatal(err)
	}
	if cust.ID != victim.ID {
		t.Fatalf("request customer = %d, want victim %d (dedupe by phone)", cust.ID, victim.ID)
	}
	if raw == "" || raw == realRaw {
		t.Fatal("scoped token missing or equals the real portal token")
	}
	// The scoped token is NOT a portal token.
	if _, _, err := s.PortalTokenByHash(ctx, portal.HashToken(raw)); !errors.Is(err, store.ErrPortalTokenNotFound) {
		t.Fatalf("scoped token resolved as portal token: err = %v", err)
	}
	// The victim's real link was not revoked/superseded.
	realTok, _, err := s.PortalTokenByHash(ctx, portal.HashToken(realRaw))
	if err != nil {
		t.Fatal(err)
	}
	if realTok.RevokedAt != "" {
		t.Fatal("attacker submit revoked the victim's real portal link")
	}
	// The scoped token resolves to exactly its own request, branch 1.
	tok, scopedReq, err := s.StorefrontTokenByHash(ctx, portal.HashToken(raw))
	if err != nil {
		t.Fatal(err)
	}
	if scopedReq.ID != req.ID || tok.BranchID != 1 || tok.RequestID != req.ID {
		t.Fatalf("scoped token = %+v req = %+v", tok, scopedReq)
	}
	if !portal.VerifyPurpose(raw, tok.TokenHash, tok.Purpose, store.StorefrontTokenPurpose, tok.ExpiresAt, tok.RevokedAt, time.Now()) {
		t.Fatal("scoped token does not verify for its own purpose")
	}
	if portal.Verify(raw, tok.TokenHash, tok.Purpose, tok.ExpiresAt, tok.RevokedAt, time.Now()) {
		t.Fatal("scoped token verifies as a portal token")
	}
	// Audit: issue is logged, token/hash never in the log entity.
	var audits int
	if err := tenantDB.QueryRow(
		"SELECT COUNT(*) FROM activity_log WHERE action = 'storefront.token_issue' AND entity_public_id = ?",
		req.PublicID).Scan(&audits); err != nil || audits != 1 {
		t.Fatalf("token_issue audit rows = %d err = %v", audits, err)
	}

	// Staff prices the attacker's request; scoped approve works for
	// THIS request only.
	priced, err := s.PriceStorefrontRequest(ctx, req.PublicID, sc, 1, 1, money.Piaster(100000), "2099-01-01")
	if err != nil {
		t.Fatal(err)
	}
	if err := s.ApproveStorefrontPriceScoped(ctx, req.ID, 2, time.Now()); !errors.Is(err, store.ErrStorefrontNotFound) {
		t.Fatalf("wrong-branch scoped approve err = %v", err)
	}
	if err := s.ApproveStorefrontPriceScoped(ctx, req.ID, 1, time.Now()); err != nil {
		t.Fatal(err)
	}

	// Proofs: own order's proof decidable; a proof on the victim's
	// other (history) order is foreign to the scoped token.
	ownProof, err := s.SubmitProof(ctx, store.ProofInput{
		OrderID: priced.OrderID, FilePath: "p.png", OriginalName: "p.png",
		Ext: ".png", SizeBytes: 10, BranchID: 1, CreatedBy: 1,
	})
	if err != nil {
		t.Fatal(err)
	}
	var victimOrderID int64
	if err := tenantDB.QueryRow("SELECT id FROM orders WHERE invoice_id = ?", inv.ID).Scan(&victimOrderID); err != nil {
		t.Fatal(err)
	}
	foreignProof, err := s.SubmitProof(ctx, store.ProofInput{
		OrderID: victimOrderID, FilePath: "f.png", OriginalName: "f.png",
		Ext: ".png", SizeBytes: 10, BranchID: 1, CreatedBy: 1,
	})
	if err != nil {
		t.Fatal(err)
	}
	proofs, err := s.ScopedProofs(ctx, req.ID, 1)
	if err != nil {
		t.Fatal(err)
	}
	if len(proofs) != 1 || proofs[0].PublicID != ownProof.PublicID {
		t.Fatalf("scoped proofs = %+v, want only own", proofs)
	}
	if _, err := s.ScopedProofFile(ctx, req.ID, 1, foreignProof.PublicID); !errors.Is(err, store.ErrProofNotFound) {
		t.Fatalf("foreign proof file err = %v", err)
	}
	if _, err := s.DecideProofScoped(ctx, req.ID, 1, foreignProof.PublicID, true, "", time.Now()); !errors.Is(err, store.ErrProofNotFound) {
		t.Fatalf("foreign proof decide err = %v", err)
	}
	if _, err := s.DecideProofScoped(ctx, req.ID, 1, ownProof.PublicID, true, "", time.Now()); err != nil {
		t.Fatal(err)
	}
}

// TestStorefrontPendingCaps: tenant pending-request cap, per-customer
// pending cap, and pending (unvetted, storefront-created) customer cap
// all refuse in the store, storing nothing extra. An existing
// (staff-created) customer can still submit when the pending-customer
// cap is full.
func TestStorefrontPendingCaps(t *testing.T) {
	s, tenantDB := sfStore(t, limits.Limits{})
	ctx := context.Background()

	seedCustomer := func(phone string, pending int) int64 {
		t.Helper()
		res, err := tenantDB.Exec(
			"INSERT INTO customers (public_id, name, phone, storefront_pending) VALUES (?, 'عميل', ?, ?)",
			fmt.Sprintf("%024x", phone), phone, pending)
		if err != nil {
			t.Fatal(err)
		}
		id, _ := res.LastInsertId()
		return id
	}
	seedRequest := func(customerID int64, n int) {
		t.Helper()
		for i := 0; i < n; i++ {
			if _, err := tenantDB.Exec(
				`INSERT INTO storefront_requests
				   (public_id, customer_id, branch_id, work_type, description, qty, needed_by, status)
				 VALUES (?, ?, 1, ?, 'شغل', 1, '2099-01-10', 'new')`,
				fmt.Sprintf("%024x", customerID*100000+int64(i)+7), customerID, store.StorefrontWorkTypes[0]); err != nil {
				t.Fatal(err)
			}
		}
	}

	// Per-customer pending cap.
	custID := seedCustomer("01011111111", 0)
	seedRequest(custID, store.MaxStorefrontPendingPerCustomer)
	if _, _, _, err := s.CreateStorefrontRequest(ctx, sfInput("عميل", "01011111111")); err == nil {
		t.Fatal("per-customer pending cap did not refuse")
	}

	// Tenant pending cap.
	otherID := seedCustomer("01022222222", 0)
	seedRequest(otherID, store.MaxStorefrontPendingRequests-store.MaxStorefrontPendingPerCustomer)
	if _, _, _, err := s.CreateStorefrontRequest(ctx, sfInput("جديد", "01033333333")); err == nil {
		t.Fatal("tenant pending cap did not refuse")
	}
	var customers int
	if err := tenantDB.QueryRow("SELECT COUNT(*) FROM customers WHERE phone = '01033333333'").Scan(&customers); err != nil || customers != 0 {
		t.Fatalf("refused submit created a customer: %d err = %v", customers, err)
	}
}

// TestStorefrontPendingCustomerCap: unvetted storefront-created
// customers are quarantined (storefront_pending) and capped; pricing
// a request clears the quarantine (staff accepted the customer).
func TestStorefrontPendingCustomerCap(t *testing.T) {
	s, tenantDB := sfStore(t, limits.Limits{})
	ctx := context.Background()
	for i := 0; i < store.MaxStorefrontPendingCustomers; i++ {
		if _, err := tenantDB.Exec(
			"INSERT INTO customers (public_id, name, phone, storefront_pending) VALUES (?, 'عميل', ?, 1)",
			fmt.Sprintf("%024x", 900000+i), fmt.Sprintf("010%08d", i)); err != nil {
			t.Fatal(err)
		}
	}
	if _, _, _, err := s.CreateStorefrontRequest(ctx, sfInput("جديد", "01555555555")); err == nil {
		t.Fatal("pending-customer cap did not refuse a new phone")
	}
	// Existing staff customer (not pending) still submits.
	if _, err := tenantDB.Exec(
		"INSERT INTO customers (public_id, name, phone, storefront_pending) VALUES (?, 'قديم', '01566666666', 0)",
		fmt.Sprintf("%024x", 999999)); err != nil {
		t.Fatal(err)
	}
	req, cust, _, err := s.CreateStorefrontRequest(ctx, sfInput("قديم", "01566666666"))
	if err != nil {
		t.Fatal(err)
	}
	_ = req
	_ = cust

	// A fresh storefront customer is quarantined until staff prices.
	s2, db2 := sfStore(t, limits.Limits{})
	req2, cust2, _, err := s2.CreateStorefrontRequest(ctx, sfInput("جديد", "01077777777"))
	if err != nil {
		t.Fatal(err)
	}
	var pending int
	if err := db2.QueryRow("SELECT storefront_pending FROM customers WHERE id = ?", cust2.ID).Scan(&pending); err != nil || pending != 1 {
		t.Fatalf("new storefront customer pending = %d err = %v, want 1", pending, err)
	}
	if _, err := s2.PriceStorefrontRequest(ctx, req2.PublicID, store.BranchScope{BranchID: 1}, 1, 1,
		money.Piaster(10000), "2099-01-01"); err != nil {
		t.Fatal(err)
	}
	if err := db2.QueryRow("SELECT storefront_pending FROM customers WHERE id = ?", cust2.ID).Scan(&pending); err != nil || pending != 0 {
		t.Fatalf("priced customer pending = %d err = %v, want 0", pending, err)
	}
}

// TestStorefrontDedupeRace: concurrent submits with the same phone
// create exactly one customer (atomic create transaction).
func TestStorefrontDedupeRace(t *testing.T) {
	s, tenantDB := sfStore(t, limits.Limits{})
	ctx := context.Background()
	const n = 8
	var wg sync.WaitGroup
	errs := make([]error, n)
	for i := 0; i < n; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			_, _, _, errs[i] = s.CreateStorefrontRequest(ctx, sfInput("عميل", "01012345678"))
		}(i)
	}
	wg.Wait()
	for i, err := range errs {
		if err != nil {
			t.Fatalf("concurrent submit %d: %v", i, err)
		}
	}
	var customers, requests int
	if err := tenantDB.QueryRow("SELECT COUNT(*) FROM customers WHERE phone = '01012345678'").Scan(&customers); err != nil {
		t.Fatal(err)
	}
	if err := tenantDB.QueryRow("SELECT COUNT(*) FROM storefront_requests").Scan(&requests); err != nil {
		t.Fatal(err)
	}
	if customers != 1 || requests != n {
		t.Fatalf("customers = %d requests = %d, want 1/%d", customers, requests, n)
	}
}

// TestStorefrontLinkedMutationGuards (P2): a priced storefront
// invoice/quotation cannot be directly finalised, discounted,
// re-customered, line-edited, converted or deleted outside the
// storefront flow; tampering behind the guards is re-verified at
// convert with a state error (never a stuck 500), and the clean
// convert still works.
func TestStorefrontLinkedMutationGuards(t *testing.T) {
	s, tenantDB := sfStore(t, limits.Limits{})
	ctx := context.Background()
	sc := store.BranchScope{BranchID: 1}

	req, cust, _, err := s.CreateStorefrontRequest(ctx, sfInput("عميل", "01012345678"))
	if err != nil {
		t.Fatal(err)
	}
	priced, err := s.PriceStorefrontRequest(ctx, req.PublicID, sc, 1, 1, money.Piaster(100000), "2099-01-01")
	if err != nil {
		t.Fatal(err)
	}
	var quotePublicID string
	if err := tenantDB.QueryRow("SELECT public_id FROM quotations WHERE id = ?", priced.QuotationID).Scan(&quotePublicID); err != nil {
		t.Fatal(err)
	}

	if _, err := s.Finalise(ctx, priced.InvoiceID, 1); !errors.Is(err, store.ErrStorefrontState) {
		t.Fatalf("direct finalise err = %v, want ErrStorefrontState", err)
	}
	if err := s.SetInvoiceDiscount(ctx, priced.InvoiceID, 10, 1); !errors.Is(err, store.ErrStorefrontState) {
		t.Fatalf("discount err = %v, want ErrStorefrontState", err)
	}
	other, err := s.AddCustomer(ctx, store.Customer{Name: "تاني", Phone: "01112345678"})
	if err != nil {
		t.Fatal(err)
	}
	if err := s.SetInvoiceCustomer(ctx, priced.InvoiceID, other.ID, 1); !errors.Is(err, store.ErrStorefrontState) {
		t.Fatalf("set customer err = %v, want ErrStorefrontState", err)
	}
	if err := s.AddLine(ctx, priced.InvoiceID, store.LineInput{Label: "زيادة", Qty: 1, UnitPrice: 100}); !errors.Is(err, store.ErrStorefrontState) {
		t.Fatalf("add line err = %v, want ErrStorefrontState", err)
	}
	if _, err := s.ConvertQuotation(ctx, quotePublicID, 1, sc); !errors.Is(err, store.ErrStorefrontState) {
		t.Fatalf("convert quotation err = %v, want ErrStorefrontState", err)
	}
	if err := s.DeleteQuotation(ctx, quotePublicID, 1, sc); !errors.Is(err, store.ErrStorefrontState) {
		t.Fatalf("delete quotation err = %v, want ErrStorefrontState", err)
	}

	// Approvals, then tamper behind the guards: convert re-verifies.
	if err := s.ApproveStorefrontPriceScoped(ctx, req.ID, 1, time.Now()); err != nil {
		t.Fatal(err)
	}
	proof, err := s.SubmitProof(ctx, store.ProofInput{
		OrderID: priced.OrderID, FilePath: "p.png", OriginalName: "p.png",
		Ext: ".png", SizeBytes: 10, BranchID: 1, CreatedBy: 1,
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.DecideProofScoped(ctx, req.ID, 1, proof.PublicID, true, "", time.Now()); err != nil {
		t.Fatal(err)
	}
	if _, err := tenantDB.Exec("UPDATE invoices SET discount_pct = 50 WHERE id = ?", priced.InvoiceID); err != nil {
		t.Fatal(err)
	}
	if _, err := s.ConvertStorefrontRequest(ctx, req.PublicID, sc, 1); !errors.Is(err, store.ErrStorefrontState) {
		t.Fatalf("tampered-discount convert err = %v, want ErrStorefrontState", err)
	}
	if _, err := tenantDB.Exec("UPDATE invoices SET discount_pct = 0, customer_id = ? WHERE id = ?", other.ID, priced.InvoiceID); err != nil {
		t.Fatal(err)
	}
	if _, err := s.ConvertStorefrontRequest(ctx, req.PublicID, sc, 1); !errors.Is(err, store.ErrStorefrontState) {
		t.Fatalf("tampered-customer convert err = %v, want ErrStorefrontState", err)
	}
	if _, err := tenantDB.Exec("UPDATE invoices SET customer_id = ? WHERE id = ?", cust.ID, priced.InvoiceID); err != nil {
		t.Fatal(err)
	}
	// A POS fee (migration 042) tampered onto the draft would raise
	// the finalised grand above the approved quotation total, which
	// the line-sum re-verification alone cannot see: convert must
	// require fee_amount = 0.
	if _, err := tenantDB.Exec("UPDATE invoices SET fee_amount = 500 WHERE id = ?", priced.InvoiceID); err != nil {
		t.Fatal(err)
	}
	if _, err := s.ConvertStorefrontRequest(ctx, req.PublicID, sc, 1); !errors.Is(err, store.ErrStorefrontState) {
		t.Fatalf("tampered-fee convert err = %v, want ErrStorefrontState", err)
	}
	if _, err := tenantDB.Exec("UPDATE invoices SET fee_amount = 0 WHERE id = ?", priced.InvoiceID); err != nil {
		t.Fatal(err)
	}
	converted, err := s.ConvertStorefrontRequest(ctx, req.PublicID, sc, 1)
	if err != nil {
		t.Fatal(err)
	}
	if converted.InvoiceStatus != store.InvoiceStatusFinalised {
		t.Fatalf("converted = %+v", converted)
	}
}

// TestStorefrontWorkOrderMonthAtPricing (P2): pricing creates the
// work order, so the work-orders/month cap is checked at pricing;
// conversion does not double-count the already-created order.
func TestStorefrontWorkOrderMonthAtPricing(t *testing.T) {
	ctx := context.Background()
	sc := store.BranchScope{BranchID: 1}

	// Cap already full: pricing refuses, request stays new, nothing created.
	s, tenantDB := sfStore(t, limits.Limits{MaxWorkOrdersMonth: 1})
	inv, err := s.CreateDraft(ctx, 1, 1)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.AddLine(ctx, inv.ID, store.LineInput{Label: "شغل", Qty: 1, UnitPrice: 100}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Finalise(ctx, inv.ID, 1); err != nil {
		t.Fatal(err)
	}
	req, _, _, err := s.CreateStorefrontRequest(ctx, sfInput("عميل", "01012345678"))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.PriceStorefrontRequest(ctx, req.PublicID, sc, 1, 1, money.Piaster(10000), "2099-01-01"); !limits.IsLimitError(err) {
		t.Fatalf("price at work-order cap err = %v, want limit error", err)
	}
	var status string
	var quotes int
	if err := tenantDB.QueryRow("SELECT status FROM storefront_requests WHERE id = ?", req.ID).Scan(&status); err != nil || status != "new" {
		t.Fatalf("request status = %q err = %v, want new", status, err)
	}
	if err := tenantDB.QueryRow("SELECT COUNT(*) FROM quotations").Scan(&quotes); err != nil || quotes != 0 {
		t.Fatalf("quotations = %d err = %v, want 0", quotes, err)
	}

	// Cap of 1, pricing takes the slot, convert still succeeds.
	s2, _ := sfStore(t, limits.Limits{MaxWorkOrdersMonth: 1})
	req2, _, _, err := s2.CreateStorefrontRequest(ctx, sfInput("عميل", "01012345678"))
	if err != nil {
		t.Fatal(err)
	}
	priced, err := s2.PriceStorefrontRequest(ctx, req2.PublicID, sc, 1, 1, money.Piaster(10000), "2099-01-01")
	if err != nil {
		t.Fatal(err)
	}
	if err := s2.ApproveStorefrontPriceScoped(ctx, req2.ID, 1, time.Now()); err != nil {
		t.Fatal(err)
	}
	proof, err := s2.SubmitProof(ctx, store.ProofInput{
		OrderID: priced.OrderID, FilePath: "p.png", OriginalName: "p.png",
		Ext: ".png", SizeBytes: 10, BranchID: 1, CreatedBy: 1,
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s2.DecideProofScoped(ctx, req2.ID, 1, proof.PublicID, true, "", time.Now()); err != nil {
		t.Fatal(err)
	}
	if _, err := s2.ConvertStorefrontRequest(ctx, req2.PublicID, sc, 1); err != nil {
		t.Fatalf("convert double-counted its own work order: %v", err)
	}
}

// TestStorefrontInboxPagination: the staff inbox list is paged with
// a total, newest first.
func TestStorefrontInboxPagination(t *testing.T) {
	s, _ := sfStore(t, limits.Limits{})
	ctx := context.Background()
	for i := 0; i < 3; i++ {
		if _, _, _, err := s.CreateStorefrontRequest(ctx,
			sfInput("عميل", fmt.Sprintf("010%08d", i+1))); err != nil {
			t.Fatal(err)
		}
	}
	page1, total, err := s.ListStorefrontRequests(ctx, store.BranchScope{BranchID: 1}, 2, 0)
	if err != nil || total != 3 || len(page1) != 2 {
		t.Fatalf("page1 = %d total = %d err = %v", len(page1), total, err)
	}
	page2, total, err := s.ListStorefrontRequests(ctx, store.BranchScope{BranchID: 1}, 2, 2)
	if err != nil || total != 3 || len(page2) != 1 {
		t.Fatalf("page2 = %d total = %d err = %v", len(page2), total, err)
	}
	if page1[0].ID == page2[0].ID {
		t.Fatal("pages overlap")
	}
}

// TestStorefrontCustomerDeleteGuard: a customer with a storefront
// request (e.g. a quarantined public-submit customer staff want to
// remove) is refused with ErrCustomerHasRecords, not an FK error.
func TestStorefrontCustomerDeleteGuard(t *testing.T) {
	s, _ := sfStore(t, limits.Limits{})
	ctx := context.Background()
	_, cust, _, err := s.CreateStorefrontRequest(ctx, sfInput("عميل", "01012345678"))
	if err != nil {
		t.Fatal(err)
	}
	if err := s.DeleteCustomer(ctx, cust.PublicID, 1, 1); !errors.Is(err, store.ErrCustomerHasRecords) {
		t.Fatalf("delete storefront customer err = %v, want ErrCustomerHasRecords", err)
	}
}
