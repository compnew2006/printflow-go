package handler_test

import (
	"database/sql"
	"io"
	"net/http"
	"net/url"
	"strings"
	"testing"

	"printflow-go/internal/limits"
)

// Owner live round 2026-12-23: amounts on the dashboard, invoices
// list and reports showed no currency beside them although the
// shop currency is configured (جنيه), and the tenant limits form
// showed raw bytes (1073741824). These tests pin the configured
// symbol (set to ريال here, so a hardcoded جنيه fails) beside the
// amounts on those three screens, and readable MB/GB limits.

func setCurrencySymbol(t *testing.T, sqldb *sql.DB, symbol string) {
	t.Helper()
	if _, err := sqldb.Exec(`UPDATE org_settings SET base_currency = 'SAR', currency_symbol = ? WHERE id = 1`, symbol); err != nil {
		t.Fatal(err)
	}
}

func TestDashboardMoneyKPIsShowConfiguredCurrency(t *testing.T) {
	sqldb := openTestDB(t)
	setCurrencySymbol(t, sqldb, "ريال")
	ts := newTestServer(t, sqldb)
	defer ts.Close()
	req, _ := http.NewRequest(http.MethodGet, ts.URL+"/", nil)
	req.AddCookie(loginSession(t, ts))
	resp, err := noRedirectClient().Do(req)
	if err != nil {
		t.Fatal(err)
	}
	body, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	html := string(body)
	// Both money cards carry the configured symbol; count cards stay bare.
	if n := strings.Count(html, `class="kpi-value">0.00 ريال<`); n != 2 {
		t.Errorf("dashboard has %d zero money KPIs with ريال, want 2:\n%s", n, html)
	}
	if n := strings.Count(html, `class="kpi-value">0<`); n != 2 {
		t.Errorf("dashboard has %d bare count KPIs, want 2:\n%s", n, html)
	}
	if strings.Contains(html, "جنيه") {
		t.Errorf("dashboard still shows hardcoded جنيه:\n%s", html)
	}
}

func TestInvoicesListShowsConfiguredCurrency(t *testing.T) {
	sqldb := openTestDB(t)
	seedSalesData(t, sqldb)
	setCurrencySymbol(t, sqldb, "ريال")
	ts := newSalesServer(t, sqldb)
	admin := loginAs(t, ts, "admin")
	status, body := getPage(t, ts, "/invoices", admin)
	if status != http.StatusOK {
		t.Fatalf("GET /invoices=%d body: %s", status, body)
	}
	for _, want := range []string{"114.00 ريال", "الإجمالي (ريال)", "المدفوع (ريال)", "المتبقي (ريال)"} {
		if !strings.Contains(body, want) {
			t.Errorf("invoices list missing %q:\n%s", want, body)
		}
	}
	if strings.Contains(body, "جنيه") {
		t.Errorf("invoices list still shows hardcoded جنيه:\n%s", body)
	}
}

func TestReportsMoneyShowConfiguredCurrency(t *testing.T) {
	sqldb := openTestDB(t)
	seedReportPageData(t, sqldb)
	seedRoleUser(t, sqldb, "0123456789abcdef01234543", "mgr-rep", "management")
	setCurrencySymbol(t, sqldb, "ريال")
	ts := newReportsServer(t, sqldb)
	mgr := loginAs(t, ts, "mgr-rep")
	status, body, _ := getCustomers(t, ts, "/reports?from=2026-12-01&to=2026-12-31", mgr)
	if status != http.StatusOK {
		t.Fatalf("reports = %d; body: %s", status, body)
	}
	// Summary money rows are labelled with the symbol (the count row
	// in the same table is not money), and every pure-money table
	// header carries it.
	for _, want := range []string{
		"إجمالي المبيعات (ريال)",
		"المبلغ (ريال)",
		"الرصيد الحالي (ريال)",
		"الإجمالي (ريال)",
		"المبيعات قبل الخصم والضريبة (ريال)",
		"الربح (بنود معروفة التكلفة) (ريال)",
	} {
		if !strings.Contains(body, want) {
			t.Errorf("reports missing %q:\n%s", want, body)
		}
	}
	if strings.Contains(body, "عدد الفواتير المقفولة (ريال)") {
		t.Errorf("reports labels the invoice count as money:\n%s", body)
	}
	if strings.Contains(body, "جنيه") {
		t.Errorf("reports still shows hardcoded جنيه:\n%s", body)
	}
}

func TestAdminTenantsLimitsReadableUnits(t *testing.T) {
	env := newTenantEnv(t)
	cookie := loginSuperAdmin(t, env.ts)

	status, body := getAdminTenants(t, env.ts, cookie)
	if status != http.StatusOK {
		t.Fatalf("GET /admin/tenants = %d; body: %s", status, body)
	}
	// Default plan: 1 GB storage, 20 MB file — shown and edited in
	// ميجا with the readable current value, never raw bytes.
	for _, want := range []string{
		`name="max_storage_mb"`, `value="1024"`, "1 جيجا",
		`name="max_file_mb"`, `value="20"`, "20 ميجا",
	} {
		if !strings.Contains(body, want) {
			t.Errorf("limits form missing %q:\n%s", want, body)
		}
	}
	for _, banned := range []string{"1073741824", "20971520", "(بايت)"} {
		if strings.Contains(body, banned) {
			t.Errorf("limits form still shows raw bytes %q:\n%s", banned, body)
		}
	}

	// Editing in ميجا stores exact bytes (10.5 ميجا = 11010048 بايت).
	form := url.Values{
		"max_storage_mb": {"2048"}, "max_file_mb": {"10.5"},
		"csrf_token": {adminCSRFToken(t, env.ts, cookie)},
	}
	resp := postForm(t, env.ts.URL+"/admin/tenants/aa/limits", form, []*http.Cookie{cookie})
	respBody, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != http.StatusFound {
		t.Fatalf("POST limits (mb) = %d, want 302; body: %s", resp.StatusCode, respBody)
	}
	lim, err := limits.For(env.sysdb, tenantID(t, env, "aa"))
	if err != nil {
		t.Fatal(err)
	}
	if lim.MaxStorageBytes != 2048<<20 || lim.MaxFileBytes != 11010048 {
		t.Errorf("stored limits = %d/%d bytes, want %d/11010048", lim.MaxStorageBytes, lim.MaxFileBytes, 2048<<20)
	}

	// The re-rendered form shows the new readable values.
	_, body = getAdminTenants(t, env.ts, cookie)
	for _, want := range []string{`value="2048"`, "2 جيجا", `value="10.5"`} {
		if !strings.Contains(body, want) {
			t.Errorf("limits form after save missing %q:\n%s", want, body)
		}
	}

	// Legacy byte keys keep working for existing clients.
	form = url.Values{"max_storage_bytes": {"12345"}, "csrf_token": {adminCSRFToken(t, env.ts, cookie)}}
	resp = postForm(t, env.ts.URL+"/admin/tenants/aa/limits", form, []*http.Cookie{cookie})
	resp.Body.Close()
	if resp.StatusCode != http.StatusFound {
		t.Fatalf("POST limits (legacy bytes) = %d, want 302", resp.StatusCode)
	}
	lim, err = limits.For(env.sysdb, tenantID(t, env, "aa"))
	if err != nil {
		t.Fatal(err)
	}
	if lim.MaxStorageBytes != 12345 {
		t.Errorf("legacy byte override = %d, want 12345", lim.MaxStorageBytes)
	}

	// Boundary: float64(math.MaxInt64) rounds up to 2^63, so
	// 2^43 = 8796093022208 ميجا is exactly the guard bound and
	// would overflow int64 bytes to a negative limit. One ميجا
	// below the bound is the largest whole-ميجا value that fits
	// and must store exactly.
	form = url.Values{"max_storage_mb": {"8796093022207"}, "csrf_token": {adminCSRFToken(t, env.ts, cookie)}}
	resp = postForm(t, env.ts.URL+"/admin/tenants/aa/limits", form, []*http.Cookie{cookie})
	resp.Body.Close()
	if resp.StatusCode != http.StatusFound {
		t.Fatalf("POST limits (one ميجا below overflow bound) = %d, want 302", resp.StatusCode)
	}
	lim, err = limits.For(env.sysdb, tenantID(t, env, "aa"))
	if err != nil {
		t.Fatal(err)
	}
	if lim.MaxStorageBytes != 8796093022207<<20 {
		t.Errorf("below-bound override = %d bytes, want %d", lim.MaxStorageBytes, int64(8796093022207)<<20)
	}

	// Ambiguous (mb + bytes for one limit) and invalid ميجا values
	// are rejected without writing.
	for name, form := range map[string]url.Values{
		"both units":             {"max_storage_mb": {"5"}, "max_storage_bytes": {"5"}},
		"negative":               {"max_file_mb": {"-5"}},
		"not number":             {"max_file_mb": {"abc"}},
		"huge":                   {"max_storage_mb": {"99999999999999999999"}},
		"overflow boundary":      {"max_storage_mb": {"8796093022208"}},
		"overflow boundary file": {"max_file_mb": {"8796093022208"}},
	} {
		form.Set("csrf_token", adminCSRFToken(t, env.ts, cookie))
		resp = postForm(t, env.ts.URL+"/admin/tenants/aa/limits", form, []*http.Cookie{cookie})
		resp.Body.Close()
		if resp.StatusCode != http.StatusBadRequest {
			t.Errorf("POST limits (%s) = %d, want 400", name, resp.StatusCode)
		}
	}
	lim, err = limits.For(env.sysdb, tenantID(t, env, "aa"))
	if err != nil {
		t.Fatal(err)
	}
	if lim.MaxStorageBytes != 8796093022207<<20 || lim.MaxFileBytes != 11010048 {
		t.Errorf("rejected limits POSTs changed stored limits to %d/%d", lim.MaxStorageBytes, lim.MaxFileBytes)
	}
}
