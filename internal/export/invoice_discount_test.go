package export_test

import (
	"bytes"
	"context"
	"strings"
	"testing"

	"printflow-go/internal/export"
	"printflow-go/internal/store"
)

// D5: the invoices CSV shows the discount percent and amount, and
// VAT/grand/remaining are computed on the discounted net — the same
// numbers as the invoice page. Seeded invoice 1: gross 100.00
// (2 x 50.00, stored line_total tampered), paid 40.00; at 10%
// discount: discount 10.00, net 90.00, VAT 12.60, grand 102.60,
// remaining 62.60.
func TestInvoicesCSVDiscount(t *testing.T) {
	sqldb := seedExportDB(t)
	if _, err := sqldb.Exec("UPDATE invoices SET discount_pct = 10 WHERE id = 1"); err != nil {
		t.Fatalf("seed discount_pct: %v", err)
	}
	var buf bytes.Buffer
	if err := export.InvoicesCSV(context.Background(), sqldb, store.BranchScope{BranchID: 1}, &buf); err != nil {
		t.Fatal(err)
	}
	out := buf.String()
	for _, want := range []string{
		"نسبة الخصم", "الخصم (جنيه)",
		"100.00", "10", "10.00", "90.00", "12.60", "102.60", "40.00", "62.60",
	} {
		if !strings.Contains(out, want) {
			t.Fatalf("invoices CSV missing %q: %s", want, out)
		}
	}
	if strings.Contains(out, "114.00") {
		t.Fatalf("invoices CSV still carries pre-discount grand 114.00: %s", out)
	}
}
