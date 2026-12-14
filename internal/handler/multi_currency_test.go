package handler_test

import (
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"printflow-go/internal/handler"
)

// Multi-currency UI: add USD @50.25 in settings, pick it on a draft
// invoice, invoice page shows $ totals + base equivalent; finalise
// and pay 136.80 USD (120 + 14%) closes it in base.
func TestMultiCurrencySettingsAndInvoiceUI(t *testing.T) {
	sqldb := openTestDB(t)
	seedRoleUser(t, sqldb, "0123456789abcdef01234581", "mgr-mc", "management")
	srv := handler.New(sqldb)
	mux := http.NewServeMux()
	mux.HandleFunc("/login", srv.Login)
	mux.HandleFunc("/logout", srv.Logout)
	mux.HandleFunc("GET /settings", srv.OrgSettingsPage)
	mux.HandleFunc("POST /settings", srv.OrgSettingsUpdate)
	mux.HandleFunc("POST /settings/currencies", srv.CurrencyUpsert)
	mux.HandleFunc("GET /invoices/{publicID}", srv.InvoiceView)
	mux.HandleFunc("POST /invoices/{publicID}/currency", srv.InvoiceSetCurrency)
	mux.HandleFunc("POST /invoices/{publicID}/finalise", srv.InvoiceFinalise)
	mux.HandleFunc("POST /invoices/{publicID}/payments", srv.InvoicePaymentCreate)
	ts := httptest.NewServer(srv.RequireCSRF(mux))
	t.Cleanup(ts.Close)

	mgr := loginAs(t, ts, "mgr-mc")
	_, body, _ := getCustomers(t, ts, "/settings", mgr)
	csrf := extractCSRFToken(t, body)
	status, body, _ := postCustomerForm(t, ts, "/settings/currencies", url.Values{
		"csrf_token": {csrf}, "code": {"USD"}, "symbol": {"$"}, "rate": {"50.25"},
	}, mgr)
	if status != http.StatusSeeOther {
		t.Fatalf("add currency = %d; body: %s", status, body)
	}
	_, body, _ = getCustomers(t, ts, "/settings", mgr)
	if !strings.Contains(body, "USD") || !strings.Contains(body, "50.25") {
		t.Fatalf("settings missing USD/50.25; body: %s", body)
	}

	inv := seedInvoiceDraft(t, sqldb, userIDByLogin(t, sqldb, "mgr-mc"), 1)
	status, body, _ = postCustomerForm(t, ts, "/invoices/"+inv.PublicID+"/currency", url.Values{
		"csrf_token": {csrf}, "currency_code": {"USD"},
	}, mgr)
	if status != http.StatusSeeOther {
		t.Fatalf("set currency = %d; body: %s", status, body)
	}
	_, body, _ = getCustomers(t, ts, "/invoices/"+inv.PublicID, mgr)
	// 120.00 + 14% = 136.80 $; base 136.80*50.25 = 6,874.20 جنيه.
	for _, want := range []string{"136.80 $", "6874.20 جنيه"} {
		if !strings.Contains(body, want) {
			t.Fatalf("invoice missing %q; body: %s", want, body)
		}
	}
	if status, body, _ := postCustomerForm(t, ts, "/invoices/"+inv.PublicID+"/finalise", url.Values{
		"csrf_token": {csrf},
	}, mgr); status != http.StatusSeeOther {
		t.Fatalf("finalise = %d; body: %s", status, body)
	}
	status, body, _ = postCustomerForm(t, ts, "/invoices/"+inv.PublicID+"/payments", url.Values{
		"csrf_token": {csrf}, "amount": {"136.80"}, "currency_code": {"USD"}, "method": {"cash"},
	}, mgr)
	if status != http.StatusSeeOther {
		t.Fatalf("pay USD = %d; body: %s", status, body)
	}
	_, body, _ = getCustomers(t, ts, "/invoices/"+inv.PublicID, mgr)
	if !strings.Contains(body, "مدفوعة بالكامل") || !strings.Contains(body, "136.80 USD") {
		t.Fatalf("paid invoice missing status/USD row; body: %s", body)
	}
}
