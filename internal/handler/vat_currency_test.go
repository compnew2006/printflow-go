package handler_test

import (
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"printflow-go/internal/handler"
)

// Finance settings: VAT 15% + SAR/ريال saved from /settings persist
// and render; a new invoice shows 15% and ريال (never جنيه) on view
// and print.
func TestSettingsVATCurrencyRenderOnInvoice(t *testing.T) {
	sqldb := openTestDB(t)
	seedRoleUser(t, sqldb, "0123456789abcdef01234571", "mgr-finance", "management")
	srv := handler.New(sqldb)
	mux := http.NewServeMux()
	mux.HandleFunc("/login", srv.Login)
	mux.HandleFunc("/logout", srv.Logout)
	mux.HandleFunc("GET /settings", srv.OrgSettingsPage)
	mux.HandleFunc("POST /settings", srv.OrgSettingsUpdate)
	mux.HandleFunc("GET /invoices/{publicID}", srv.InvoiceView)
	mux.HandleFunc("GET /invoices/{publicID}/print", srv.InvoicePrintView)
	ts := httptest.NewServer(srv.RequireCSRF(mux))
	t.Cleanup(ts.Close)

	mgr := loginAs(t, ts, "mgr-finance")
	_, body, _ := getCustomers(t, ts, "/settings", mgr)
	csrf := extractCSRFToken(t, body)
	status, body, _ := postCustomerForm(t, ts, "/settings", url.Values{
		"csrf_token":      {csrf},
		"name":            {"مطبعة الرياض"},
		"vat_percent":     {"15"},
		"base_currency":   {"SAR"},
		"currency_symbol": {"ريال"},
	}, mgr)
	if status != http.StatusSeeOther {
		t.Fatalf("save finance = %d; body: %s", status, body)
	}
	_, body, _ = getCustomers(t, ts, "/settings", mgr)
	for _, want := range []string{`value="15"`, `value="SAR"`, `value="ريال"`} {
		if !strings.Contains(body, want) {
			t.Fatalf("settings missing %q; body: %s", want, body)
		}
	}
	// Invalid VAT is 422 and stores nothing.
	status, _, _ = postCustomerForm(t, ts, "/settings", url.Values{
		"csrf_token": {csrf}, "vat_percent": {"150"},
		"base_currency": {"SAR"}, "currency_symbol": {"ريال"},
	}, mgr)
	if status != http.StatusUnprocessableEntity {
		t.Fatalf("VAT 150%% = %d, want 422", status)
	}

	inv := seedInvoiceDraft(t, sqldb, userIDByLogin(t, sqldb, "mgr-finance"), 1)
	for _, path := range []string{"/invoices/" + inv.PublicID, "/invoices/" + inv.PublicID + "/print"} {
		status, body, _ = getCustomers(t, ts, path, mgr)
		if status != http.StatusOK {
			t.Fatalf("GET %s = %d; body: %s", path, status, body)
		}
		// Line 120.00 + 15% VAT 18.00 = 138.00 ريال. Percent and
		// VAT amount sit in bidi-isolated spans (polish Group C)
		// so "15%" never renders "%15" in RTL.
		for _, want := range []string{`ضريبة القيمة المضافة <span class="pct">15%</span>`, `<span class="money">18.00</span> ريال`, `<span class="money">138.00</span> ريال`} {
			if !strings.Contains(body, want) {
				t.Fatalf("%s missing %q; body: %s", path, want, body)
			}
		}
		if strings.Contains(body, "جنيه") {
			t.Fatalf("%s still shows جنيه; body: %s", path, body)
		}
	}
}

// An identity-only submit (empty vat_percent) keeps the stored VAT
// rate instead of resetting it to the 14% default.
func TestSettingsEmptyVATPercentKeepsStoredRate(t *testing.T) {
	sqldb := openTestDB(t)
	seedRoleUser(t, sqldb, "0123456789abcdef01234572", "mgr-finance2", "management")
	srv := handler.New(sqldb)
	mux := http.NewServeMux()
	mux.HandleFunc("/login", srv.Login)
	mux.HandleFunc("/logout", srv.Logout)
	mux.HandleFunc("GET /settings", srv.OrgSettingsPage)
	mux.HandleFunc("POST /settings", srv.OrgSettingsUpdate)
	ts := httptest.NewServer(srv.RequireCSRF(mux))
	t.Cleanup(ts.Close)

	mgr := loginAs(t, ts, "mgr-finance2")
	_, body, _ := getCustomers(t, ts, "/settings", mgr)
	csrf := extractCSRFToken(t, body)
	if status, body, _ := postCustomerForm(t, ts, "/settings", url.Values{
		"csrf_token": {csrf}, "vat_percent": {"15"},
		"base_currency": {"SAR"}, "currency_symbol": {"ريال"},
	}, mgr); status != http.StatusSeeOther {
		t.Fatalf("save 15%% = %d; body: %s", status, body)
	}
	// Empty vat_percent (and empty currency fields): identity only.
	if status, body, _ := postCustomerForm(t, ts, "/settings", url.Values{
		"csrf_token": {csrf}, "name": {"مطبعة الرياض"},
		"vat_percent": {""}, "base_currency": {""}, "currency_symbol": {""},
	}, mgr); status != http.StatusSeeOther {
		t.Fatalf("identity-only save = %d; body: %s", status, body)
	}
	var vatBps int
	var baseCurrency string
	if err := sqldb.QueryRow(`SELECT vat_bps, base_currency FROM org_settings WHERE id = 1`).Scan(&vatBps, &baseCurrency); err != nil {
		t.Fatal(err)
	}
	if vatBps != 1500 || baseCurrency != "SAR" {
		t.Fatalf("stored finance after empty submit = %d bps %s, want 1500 SAR", vatBps, baseCurrency)
	}
}
