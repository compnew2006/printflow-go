package store_test

import (
	"context"
	"errors"
	"testing"
	"time"

	"printflow-go/internal/limits"
	"printflow-go/internal/money"
	"printflow-go/internal/store"
)

// TestStorefrontScenario is the EgyPrint item-2 acceptance scenario:
// public custom request -> staff prices it (quotation + draft invoice
// + work order) -> customer approves price AND proof (existing portal
// proof decision) -> staff converts (invoice finalised, quotation
// converted). Money is piasters end to end: net 1000.00 EGP entered
// by staff, quotation/grand = 1140.00 with 14% VAT.
func TestStorefrontScenario(t *testing.T) {
	tenantDB := openTenantDB(t)
	s := store.NewStore(tenantDB, limits.Limits{
		MaxCustomers: 500, MaxInvoicesMonth: 500, MaxWorkOrdersMonth: 500, MaxBranches: 3,
	})
	ctx := context.Background()
	sc := store.BranchScope{BranchID: 1}

	req, cust, _, err := s.CreateStorefrontRequest(ctx, store.StorefrontInput{
		Name: "سارة العميلة", Phone: "+20 101 234 5678", BranchID: 1,
		WorkType: store.StorefrontWorkTypes[0], Description: "فلاير افتتاح محل",
		Dimensions: "A5", Qty: 500, Material: "كوشيه 150", Finish: "سولفان مطفي",
		NeededBy: "2099-01-10",
	})
	if err != nil {
		t.Fatal(err)
	}
	if req.Status != store.StorefrontStatusNew || cust.Phone != "01012345678" {
		t.Fatalf("request = %+v customer = %+v", req, cust)
	}

	// Same WhatsApp number in local format reuses the customer.
	_, cust2, _, err := s.CreateStorefrontRequest(ctx, store.StorefrontInput{
		Name: "سارة", Phone: "01012345678", BranchID: 1,
		WorkType: store.StorefrontWorkTypes[1], Description: "كروت شخصية",
		Qty: 100, NeededBy: "2099-01-12",
	})
	if err != nil {
		t.Fatal(err)
	}
	if cust2.ID != cust.ID {
		t.Fatalf("customer not reused by phone: %d != %d", cust2.ID, cust.ID)
	}

	// Convert before pricing/approvals is refused.
	if _, err := s.ConvertStorefrontRequest(ctx, req.PublicID, sc, 1); !errors.Is(err, store.ErrStorefrontState) {
		t.Fatalf("early convert err = %v, want ErrStorefrontState", err)
	}

	priced, err := s.PriceStorefrontRequest(ctx, req.PublicID, sc, 1, 1,
		money.Piaster(100000), "2099-01-01")
	if err != nil {
		t.Fatal(err)
	}
	if priced.Status != store.StorefrontStatusPriced || priced.QuotationTotal != 114000 ||
		priced.InvoiceID == 0 || priced.OrderID == 0 || priced.OrderPublicID == "" {
		t.Fatalf("priced = %+v", priced)
	}
	// Double pricing is refused.
	if _, err := s.PriceStorefrontRequest(ctx, req.PublicID, sc, 1, 1,
		money.Piaster(1), "2099-01-01"); !errors.Is(err, store.ErrStorefrontState) {
		t.Fatalf("double price err = %v", err)
	}
	// Convert before customer approvals is refused.
	if _, err := s.ConvertStorefrontRequest(ctx, req.PublicID, sc, 1); !errors.Is(err, store.ErrStorefrontState) {
		t.Fatalf("convert before approvals err = %v", err)
	}
	// A foreign customer cannot approve the price.
	if err := s.ApproveStorefrontPrice(ctx, cust.ID+999, 0, req.PublicID, time.Now()); !errors.Is(err, store.ErrStorefrontNotFound) {
		t.Fatalf("foreign approve err = %v", err)
	}
	if err := s.ApproveStorefrontPrice(ctx, cust.ID, 0, req.PublicID, time.Now()); err != nil {
		t.Fatal(err)
	}

	// Staff uploads a proof on the priced order; customer approves it
	// through the existing DecideProof portal path.
	proof, err := s.SubmitProof(ctx, store.ProofInput{
		OrderID: priced.OrderID, FilePath: "proof.png", OriginalName: "proof.png",
		Ext: ".png", SizeBytes: 10, BranchID: 1, CreatedBy: 1,
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.DecideProof(ctx, cust.ID, 0, proof.PublicID, true, "", time.Now()); err != nil {
		t.Fatal(err)
	}

	converted, err := s.ConvertStorefrontRequest(ctx, req.PublicID, sc, 1)
	if err != nil {
		t.Fatal(err)
	}
	if converted.Status != store.StorefrontStatusConverted || converted.InvoiceNumber == "" ||
		converted.InvoiceStatus != store.InvoiceStatusFinalised {
		t.Fatalf("converted = %+v", converted)
	}
	var quoteStatus, stage string
	if err := tenantDB.QueryRow("SELECT status FROM quotations WHERE id = ?", converted.QuotationID).Scan(&quoteStatus); err != nil {
		t.Fatal(err)
	}
	if err := tenantDB.QueryRow(
		"SELECT st.name FROM orders o JOIN stages st ON st.id = o.stage_id WHERE o.id = ?",
		converted.OrderID).Scan(&stage); err != nil {
		t.Fatal(err)
	}
	if quoteStatus != store.QuotationStatusConverted || stage != "طباعة" {
		t.Fatalf("quotation status = %q stage = %q", quoteStatus, stage)
	}
	totals, err := s.InvoiceTotalsDetailed(ctx, converted.InvoiceID)
	if err != nil {
		t.Fatal(err)
	}
	if totals.Net != 100000 || totals.VAT != 14000 || totals.Grand != 114000 {
		t.Fatalf("totals = %+v", totals)
	}
}

// TestStorefrontValidationAndBranchScope: bad phone/work type/qty are
// validation refusals storing nothing, and a branch-scoped inbox
// never lists another branch's request.
func TestStorefrontValidationAndBranchScope(t *testing.T) {
	tenantDB := openTenantDB(t)
	s := store.NewStore(tenantDB, limits.Limits{
		MaxCustomers: 500, MaxInvoicesMonth: 500, MaxWorkOrdersMonth: 500, MaxBranches: 3,
	})
	ctx := context.Background()
	base := store.StorefrontInput{
		Name: "عميل", Phone: "01012345678", BranchID: 1,
		WorkType: store.StorefrontWorkTypes[0], Description: "شغل", Qty: 10,
		NeededBy: "2099-01-10",
	}
	for _, mutate := range []func(*store.StorefrontInput){
		func(in *store.StorefrontInput) { in.Phone = "12345" },
		func(in *store.StorefrontInput) { in.WorkType = "مش موجود" },
		func(in *store.StorefrontInput) { in.Qty = 0 },
		func(in *store.StorefrontInput) { in.Description = " " },
		func(in *store.StorefrontInput) { in.NeededBy = "2020-01-01" },
		func(in *store.StorefrontInput) { in.BranchID = 999 },
	} {
		in := base
		mutate(&in)
		if _, _, _, err := s.CreateStorefrontRequest(ctx, in); !errors.Is(err, store.ErrValidation) {
			t.Fatalf("input %+v err = %v, want validation", in, err)
		}
	}
	var n int
	if err := tenantDB.QueryRow("SELECT COUNT(*) FROM storefront_requests").Scan(&n); err != nil || n != 0 {
		t.Fatalf("requests after refusals = %d, err = %v", n, err)
	}

	if _, err := tenantDB.Exec(
		"INSERT INTO branches (id, public_id, name) VALUES (2, '000000000000000000000002', 'فرع تاني')",
	); err != nil {
		t.Fatal(err)
	}
	in := base
	in.BranchID = 2
	if _, _, _, err := s.CreateStorefrontRequest(ctx, in); err != nil {
		t.Fatal(err)
	}
	list, _, err := s.ListStorefrontRequests(ctx, store.BranchScope{BranchID: 1}, 50, 0)
	if err != nil {
		t.Fatal(err)
	}
	if len(list) != 0 {
		t.Fatalf("branch 1 inbox leaked branch 2 request: %+v", list)
	}
	list, _, err = s.ListStorefrontRequests(ctx, store.BranchScope{CrossBranch: true}, 50, 0)
	if err != nil || len(list) != 1 {
		t.Fatalf("cross inbox = %+v err = %v", list, err)
	}
}
