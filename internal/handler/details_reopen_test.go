package handler_test

import (
	"context"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"testing"

	"printflow-go/internal/limits"
	"printflow-go/internal/store"
)

// Instinct #258/#259: the supplier payment/adjustment forms live
// behind <details>; after a validation error the re-render must
// reopen the SAME supplier's SAME form (open attribute), keep the
// entered values, show the error at the form, and focus the field
// to fix — otherwise the user hunts for the wrong field. Same
// pattern for storefront-request actions.
func TestSupplierDetailsReopenAfterValidationError(t *testing.T) {
	ctx := context.Background()
	sqldb := openTestDB(t)
	st := store.NewStore(sqldb, limits.Limits{MaxBranches: 3})
	first, err := st.AddSupplier(ctx, store.Supplier{Name: "مورد أول"})
	if err != nil {
		t.Fatal(err)
	}
	second, err := st.AddSupplier(ctx, store.Supplier{Name: "مورد تاني"})
	if err != nil {
		t.Fatal(err)
	}
	ts := newInventoryTreasuryServer(t, sqldb)
	cookie := loginAs(t, ts, "admin")
	status, body, _ := getCustomers(t, ts, "/suppliers", cookie)
	if status != http.StatusOK {
		t.Fatalf("GET /suppliers = %d; %s", status, body)
	}
	csrf := extractCSRFToken(t, body)
	if strings.Contains(body, "<details class=\"supplier-actions\" id=") &&
		strings.Contains(body, " open>") {
		t.Fatalf("fresh GET /suppliers has an open supplier details; %s", body)
	}

	// Bad payment amount for the SECOND supplier.
	status, body, _ = postCustomerForm(t, ts, "/suppliers/"+second.PublicID+"/payment", url.Values{
		"csrf_token": {csrf}, "amount": {"abc"}, "note": {"دفعة جزئية"},
	}, cookie)
	if status != http.StatusUnprocessableEntity {
		t.Fatalf("bad payment = %d, want 422; %s", status, body)
	}
	if n := strings.Count(body, " open>"); n != 1 {
		t.Fatalf("open details count = %d, want exactly 1; %s", n, body)
	}
	openAt := strings.Index(body, " open>")
	formAt := strings.Index(body, `action="/suppliers/`+second.PublicID+`/payment"`)
	if openAt < 0 || formAt < 0 || formAt < openAt {
		t.Fatalf("second supplier's payment form is not inside the open details; %s", body)
	}
	if !strings.Contains(body, `id="supplier-payment-`+second.PublicID+`" open>`) {
		t.Fatalf("open details is not the second supplier's payment anchor; %s", body)
	}
	if strings.Contains(body, `id="supplier-payment-`+first.PublicID+`" open>`) ||
		strings.Contains(body, `id="supplier-adjustment-`+second.PublicID+`" open>`) {
		t.Fatalf("a different supplier/form details opened; %s", body)
	}
	for _, want := range []string{
		"اكتب مبلغ الدفعة بالجنيه صح", // error visible
		`value="abc"`,        // entered amount preserved
		`value="دفعة جزئية"`, // entered note preserved
		"autofocus",          // focus lands on the field to fix
	} {
		if !strings.Contains(body, want) {
			t.Fatalf("payment error re-render missing %q; %s", want, body)
		}
	}

	// Adjustment with a missing required note for the FIRST supplier.
	status, body, _ = postCustomerForm(t, ts, "/suppliers/"+first.PublicID+"/adjustment", url.Values{
		"csrf_token": {csrf}, "kind": {"credit_note"}, "amount": {"250"}, "note": {""},
	}, cookie)
	if status != http.StatusUnprocessableEntity {
		t.Fatalf("adjustment without note = %d, want 422; %s", status, body)
	}
	if n := strings.Count(body, " open>"); n != 1 {
		t.Fatalf("open details count = %d, want exactly 1; %s", n, body)
	}
	if !strings.Contains(body, `id="supplier-adjustment-`+first.PublicID+`" open>`) {
		t.Fatalf("first supplier's adjustment details did not reopen; %s", body)
	}
	if !strings.Contains(body, `value="250"`) {
		t.Fatalf("adjustment amount not preserved; %s", body)
	}
	// Focus on the note field (the missing one), not the amount.
	noteAt := strings.Index(body, `name="note" value="" required autofocus`)
	if noteAt < 0 {
		t.Fatalf("adjustment note field not focused; %s", body)
	}
}

func TestStorefrontRequestDetailsReopenAfterValidationError(t *testing.T) {
	sqldb := openTestDB(t)
	ts, _ := newStorefrontServer(t, sqldb)
	status, body, cookies := getWithCookies(t, ts, "/shop/legacy")
	if status != http.StatusOK {
		t.Fatalf("GET shop = %d; %s", status, body)
	}
	csrfCookie := cookieNamed(cookies, "pf_csrf")
	csrf := extractCSRFToken(t, body)
	status, body = postMultipart(t, ts, "/shop/legacy/request", shopFields(csrf),
		"file", "design.png", tinyPNG, csrfCookie)
	if status != http.StatusOK {
		t.Fatalf("POST shop request = %d; %s", status, body)
	}
	admin := loginAs(t, ts, "admin")
	status, body, _ = getWithCookies(t, ts, "/storefront-requests", admin)
	if status != http.StatusOK {
		t.Fatalf("inbox = %d; %s", status, body)
	}
	reqID := regexp.MustCompile(`/storefront-requests/([0-9a-f]{24})/price`).FindStringSubmatch(body)
	if reqID == nil {
		t.Fatalf("inbox has no price form; %s", body)
	}
	adminCSRF := extractCSRFToken(t, body)

	status, body = postMultipart(t, ts, "/storefront-requests/"+reqID[1]+"/price",
		map[string]string{
			"csrf_token": adminCSRF, "total": "abc",
			"valid_until": "2099-01-01", "branch_id": "1",
		}, "", "", nil, admin)
	if status != http.StatusUnprocessableEntity {
		t.Fatalf("bad price = %d, want 422; %s", status, body)
	}
	if !strings.Contains(body, `id="request-actions-`+reqID[1]+`" open>`) {
		t.Fatalf("request actions details did not reopen for the priced request; %s", body)
	}
	if n := strings.Count(body, " open>"); n != 1 {
		t.Fatalf("open details count = %d, want exactly 1; %s", n, body)
	}
	for _, want := range []string{
		"إجمالي الطلب لازم يكون مبلغ صحيح", // error visible
		`value="abc"`, // entered total preserved
		"autofocus",
	} {
		if !strings.Contains(body, want) {
			t.Fatalf("price error re-render missing %q; %s", want, body)
		}
	}
}

// Wallet-choice error (unknown/out-of-scope wallet) must focus the
// wallet picker, not the amount field.
func TestSupplierPaymentWalletErrorFocusesWallet(t *testing.T) {
	ctx := context.Background()
	sqldb := openTestDB(t)
	st := store.NewStore(sqldb, limits.Limits{MaxBranches: 3})
	sup, err := st.AddSupplier(ctx, store.Supplier{Name: "مورد محفظة"})
	if err != nil {
		t.Fatal(err)
	}
	ts := newInventoryTreasuryServer(t, sqldb)
	cookie := loginAs(t, ts, "admin")
	_, body, _ := getCustomers(t, ts, "/suppliers", cookie)
	csrf := extractCSRFToken(t, body)
	status, body, _ := postCustomerForm(t, ts, "/suppliers/"+sup.PublicID+"/payment", url.Values{
		"csrf_token": {csrf}, "amount": {"500"}, "wallet": {"nonexistent-wallet-id"},
	}, cookie)
	if status != http.StatusUnprocessableEntity {
		t.Fatalf("bad wallet = %d, want 422; %s", status, body)
	}
	errID := "supplier-payment-" + sup.PublicID + "-error"
	if !strings.Contains(body, `<select name="wallet" autofocus aria-invalid="true" aria-describedby="`+errID+`">`) {
		t.Fatalf("wallet picker not focused/described-by error on wallet error; %s", body)
	}
	if !strings.Contains(body, `<p class="error" id="`+errID+`" role="alert">`) {
		t.Fatalf("wallet error not an alert with id %q; %s", errID, body)
	}
	if strings.Contains(body, `value="500" required autofocus`) {
		t.Fatalf("amount field focused on wallet error; %s", body)
	}
}
