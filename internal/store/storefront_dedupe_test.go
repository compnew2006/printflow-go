package store_test

import (
	"context"
	"fmt"
	"testing"

	"printflow-go/internal/limits"
	"printflow-go/internal/store"
)

// TestStorefrontDedupeStoredPhoneVariants: a staff-created customer
// whose stored number is spaced/dashed/Arabic-Indic digits, or sits
// in the whatsapp field instead of phone, must be reused by a
// storefront order with the same number — not duplicated
// (walkthrough defect: same name/phone created a second customer).
func TestStorefrontDedupeStoredPhoneVariants(t *testing.T) {
	cases := []struct {
		name     string
		phone    string
		whatsapp string
	}{
		{"spaced", "0100 123 4567", ""},
		{"dashed", "0100-123-4567", ""},
		{"arabic digits", "٠١٠٠١٢٣٤٥٦٧", ""},
		{"whatsapp field only", "", "01001234567"},
		{"whatsapp spaced intl", "0223456789", "+20 100 123 4567"},
	}
	for i, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			ctx := context.Background()
			db := openTenantDB(t)
			s := store.NewStore(db, limits.Limits{MaxCustomers: 500, MaxBranches: 3})
			if _, err := db.Exec(
				`INSERT INTO customers (public_id, name, phone, whatsapp, balance)
				 VALUES (?, 'عميل موجود', ?, ?, 0)`,
				fmt.Sprintf("dedupe%018d", i), tc.phone, tc.whatsapp); err != nil {
				t.Fatal(err)
			}
			_, cust, _, err := s.CreateStorefrontRequest(ctx, store.StorefrontInput{
				Name: "عميل موجود", Phone: "01001234567", BranchID: 1,
				WorkType: store.StorefrontWorkTypes[0], Description: "طلب متجر",
				Qty: 10, NeededBy: "2099-01-10",
			})
			if err != nil {
				t.Fatal(err)
			}
			var count int
			if err := db.QueryRow(`SELECT COUNT(*) FROM customers`).Scan(&count); err != nil {
				t.Fatal(err)
			}
			if count != 1 || cust.Name != "عميل موجود" {
				t.Fatalf("customers = %d, reused = %+v; want exactly the existing customer", count, cust)
			}
		})
	}
}

// TestNormalizeEgyptianMobileArabicDigits: customers typing the
// number with Arabic-Indic digits are accepted and normalised.
func TestNormalizeEgyptianMobileArabicDigits(t *testing.T) {
	got, ok := store.NormalizeEgyptianMobile("٠١٠٠ ١٢٣ ٤٥٦٧")
	if !ok || got != "01001234567" {
		t.Fatalf("NormalizeEgyptianMobile(arabic) = %q, %v; want 01001234567, true", got, ok)
	}
}

// TestStorefrontDedupeMixedScriptDigits (Instinct): a stored number
// mixing Arabic-Indic and Latin digits with separators must still
// dedupe — the normalised searchable phone value, not last-4 LIKE
// patterns per digit script.
func TestStorefrontDedupeMixedScriptDigits(t *testing.T) {
	ctx := context.Background()
	db := openTenantDB(t)
	s := store.NewStore(db, limits.Limits{MaxCustomers: 500, MaxBranches: 3})
	if _, err := s.AddCustomer(ctx, store.Customer{
		Name: "عميل موجود", Phone: "٠1٠0 123-٤٥٦7",
	}); err != nil {
		t.Fatal(err)
	}
	_, cust, _, err := s.CreateStorefrontRequest(ctx, store.StorefrontInput{
		Name: "عميل موجود", Phone: "01001234567", BranchID: 1,
		WorkType: store.StorefrontWorkTypes[0], Description: "طلب متجر",
		Qty: 10, NeededBy: "2099-01-10",
	})
	if err != nil {
		t.Fatal(err)
	}
	var count int
	if err := db.QueryRow(`SELECT COUNT(*) FROM customers`).Scan(&count); err != nil {
		t.Fatal(err)
	}
	if count != 1 || cust.Phone != "٠1٠0 123-٤٥٦7" {
		t.Fatalf("customers = %d, reused = %+v; want the existing mixed-script customer", count, cust)
	}
}
