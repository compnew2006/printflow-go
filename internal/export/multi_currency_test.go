package export_test

import (
	"bytes"
	"context"
	"encoding/csv"
	"strconv"
	"strings"
	"testing"

	"printflow-go/internal/export"
	"printflow-go/internal/store"
)

// Invoices CSV with a foreign invoice: every amount column is base
// currency and the columns foot (gross − discount = net, net + VAT
// + fee = grand, grand − paid = remaining); the currency code and
// the invoice-currency grand ride in their own columns.
// Seeded invoice 1 becomes USD @50.25, 10% discount, $5.00 fee:
// gross $100, discount $10, net $90, VAT $12.60, grand $107.60;
// base grand 5406.90, paid 40.00 base, remaining 5366.90.
func TestInvoicesCSVMultiCurrencyBaseColumnsFoot(t *testing.T) {
	sqldb := seedExportDB(t)
	if _, err := sqldb.Exec(`UPDATE invoices SET discount_pct = 10, fee_amount = 500,
		currency_code = 'USD', exchange_rate_micro = 50250000 WHERE id = 1`); err != nil {
		t.Fatal(err)
	}
	var buf bytes.Buffer
	if err := export.InvoicesCSV(context.Background(), sqldb, store.BranchScope{BranchID: 1}, &buf); err != nil {
		t.Fatal(err)
	}
	r := csv.NewReader(strings.NewReader(strings.TrimPrefix(buf.String(), "\ufeff")))
	records, err := r.ReadAll()
	if err != nil {
		t.Fatal(err)
	}
	if len(records) != 2 {
		t.Fatalf("records = %d, want header + 1 row: %v", len(records), records)
	}
	header, row := records[0], records[1]
	if len(header) != len(row) {
		t.Fatalf("header %d cols, row %d cols", len(header), len(row))
	}
	col := map[string]string{}
	for i, h := range header {
		col[h] = row[i]
	}
	want := map[string]string{
		"قبل الخصم (جنيه)":        "5025.00",
		"نسبة الخصم %":            "10",
		"الخصم (جنيه)":            "502.50",
		"قبل الضريبة (جنيه)":      "4522.50",
		"الضريبة (جنيه)":          "633.15",
		"رسوم دفع (جنيه)":         "251.25",
		"الإجمالي (جنيه)":         "5406.90",
		"العملة":                  "USD",
		"الإجمالي بعملة الفاتورة": "107.60",
		"المدفوع (جنيه)":          "40.00",
		"المتبقي (جنيه)":          "5366.90",
	}
	for h, v := range want {
		if col[h] != v {
			t.Errorf("column %q = %q, want %q (row %v)", h, col[h], v, row)
		}
	}
	piasters := func(h string) int64 {
		f, err := strconv.ParseFloat(col[h], 64)
		if err != nil {
			t.Fatalf("column %q not numeric: %v", h, err)
		}
		return int64(f*100 + 0.5)
	}
	if piasters("قبل الخصم (جنيه)")-piasters("الخصم (جنيه)") != piasters("قبل الضريبة (جنيه)") {
		t.Error("gross − discount != net")
	}
	if piasters("قبل الضريبة (جنيه)")+piasters("الضريبة (جنيه)")+piasters("رسوم دفع (جنيه)") != piasters("الإجمالي (جنيه)") {
		t.Error("net + VAT + fee != grand")
	}
	if piasters("الإجمالي (جنيه)")-piasters("المدفوع (جنيه)") != piasters("المتبقي (جنيه)") {
		t.Error("grand − paid != remaining")
	}
}
