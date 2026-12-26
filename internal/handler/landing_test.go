package handler_test

import (
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"printflow-go/internal/db"
	"printflow-go/internal/handler"
)

// assertPrivateNoStore pins the cache headers every response that
// varies with the session cookie must carry (GET / and /pricing,
// anonymous and signed-in alike): a shared cache must never replay
// the public variant for a signed-in user or vice versa.
func assertPrivateNoStore(t *testing.T, resp *http.Response, what string) {
	t.Helper()
	if got := resp.Header.Get("Cache-Control"); got != "private, no-store" {
		t.Errorf("%s Cache-Control = %q, want %q", what, got, "private, no-store")
	}
	if got := resp.Header.Values("Vary"); len(got) != 1 || got[0] != "Cookie" {
		t.Errorf("%s Vary = %q, want exactly [%q]", what, got, "Cookie")
	}
}

// Anonymous GET / is the public landing page: 200, features, the
// three published prices (monthly + annual), the trial, a login
// link — and no cookie at all, so it can never rotate a login CSRF
// token, and no tenant/session data of any kind.
func TestLandingAnonymous(t *testing.T) {
	ts := newTestServer(t, openTestDB(t))
	defer ts.Close()
	resp, err := noRedirectClient().Get(ts.URL + "/")
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(resp.Body)
	html := string(body)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("anonymous GET / status = %d, want 200; body: %s", resp.StatusCode, html)
	}
	if len(resp.Cookies()) != 0 {
		t.Errorf("landing set cookies %v, want none", resp.Cookies())
	}
	assertPrivateNoStore(t, resp, "anonymous GET /")
	for _, want := range []string{
		"landing-page", "تسعير 11 نوع شغل", "بوابة عميل", "نقطة بيع",
		"الأساسية", "الاحترافية", "الأعمال", "الأكثر اختيارًا",
		"499 جنيه", "999 جنيه", "1,999 جنيه",
		"4,990 جنيه", "9,990 جنيه", "19,990 جنيه",
		"تجربة مجانية 14 يوم", `href="/login"`, `id="pricing"`,
		"billing-annual",
	} {
		if !strings.Contains(html, want) {
			t.Errorf("landing missing %q", want)
		}
	}
	// No dashboard, no session artefacts, no tenant identity.
	for _, banned := range []string{"csrf_token", "تسجيل الخروج", "لوحة التحكم"} {
		if strings.Contains(html, banned) {
			t.Errorf("landing leaks %q", banned)
		}
	}
}

// A signed-in user still gets the dashboard at /, never the landing.
func TestLandingSignedInGetsDashboard(t *testing.T) {
	ts := newTestServer(t, openTestDB(t))
	defer ts.Close()
	cookie := loginSession(t, ts)
	req, _ := http.NewRequest(http.MethodGet, ts.URL+"/", nil)
	req.AddCookie(cookie)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(resp.Body)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("signed-in GET / status = %d, want 200", resp.StatusCode)
	}
	if strings.Contains(string(body), "landing-page") {
		t.Error("signed-in user got the landing page instead of the dashboard")
	}
	assertPrivateNoStore(t, resp, "signed-in GET /")
}

// /pricing lands on the pricing section of the one landing page.
func TestPricingRedirectsToSection(t *testing.T) {
	srv := handler.New(openTestDB(t))
	mux := http.NewServeMux()
	mux.HandleFunc("GET /pricing", srv.Pricing)
	ts := httptest.NewServer(mux)
	defer ts.Close()
	resp, err := noRedirectClient().Get(ts.URL + "/pricing")
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusFound || resp.Header.Get("Location") != "/#pricing" {
		t.Fatalf("GET /pricing = %d %q, want 302 /#pricing",
			resp.StatusCode, resp.Header.Get("Location"))
	}
	assertPrivateNoStore(t, resp, "anonymous GET /pricing")
}

// The published catalog and the seeded system plans are one truth:
// every tier exists in the system DB with exactly the catalog
// limits, pro mirrors default, and annual is ten months.
func TestPricingPlansMatchSystemDB(t *testing.T) {
	sysdb, err := db.OpenSystem(t.TempDir() + "/system.db")
	if err != nil {
		t.Fatal(err)
	}
	defer sysdb.Close()
	if len(handler.PricingPlans) != 3 {
		t.Fatalf("PricingPlans = %d tiers, want 3", len(handler.PricingPlans))
	}
	featured := 0
	for _, p := range handler.PricingPlans {
		if p.Featured {
			featured++
		}
		if p.AnnualEGP() != p.MonthlyEGP*10 {
			t.Errorf("%s annual = %d, want %d", p.ID, p.AnnualEGP(), p.MonthlyEGP*10)
		}
		var users, customers, orders, invoices, branches, employees int
		var storage, file int64
		err := sysdb.QueryRow(
			`SELECT max_users, max_customers, max_work_orders_month,
			        max_invoices_month, max_branches, max_employees,
			        max_storage_bytes, max_file_bytes
			 FROM plans WHERE name = ?`, p.ID).
			Scan(&users, &customers, &orders, &invoices, &branches, &employees, &storage, &file)
		if err != nil {
			t.Fatalf("plan %s not seeded: %v", p.ID, err)
		}
		if users != p.Users || customers != p.Customers || orders != p.OrdersMonth ||
			invoices != p.InvoicesMonth || branches != p.Branches ||
			employees != p.Employees || storage != p.StorageBytes || file != p.FileBytes {
			t.Errorf("plan %s DB limits (%d,%d,%d,%d,%d,%d,%d,%d) != catalog (%d,%d,%d,%d,%d,%d,%d,%d)",
				p.ID, users, customers, orders, invoices, branches, employees, storage, file,
				p.Users, p.Customers, p.OrdersMonth, p.InvoicesMonth, p.Branches,
				p.Employees, p.StorageBytes, p.FileBytes)
		}
	}
	if featured != 1 {
		t.Errorf("featured tiers = %d, want exactly 1", featured)
	}
	// pro == default, and default still exists for old tenants.
	var diff int
	if err := sysdb.QueryRow(
		`SELECT COUNT(*) FROM plans a JOIN plans b ON a.name='pro' AND b.name='default'
		 WHERE a.max_users<>b.max_users OR a.max_customers<>b.max_customers
		    OR a.max_work_orders_month<>b.max_work_orders_month
		    OR a.max_invoices_month<>b.max_invoices_month
		    OR a.max_branches<>b.max_branches OR a.max_employees<>b.max_employees
		    OR a.max_storage_bytes<>b.max_storage_bytes
		    OR a.max_file_bytes<>b.max_file_bytes`).Scan(&diff); err != nil {
		t.Fatal(err)
	}
	if diff != 0 {
		t.Error("pro limits differ from default")
	}
}

// A signed-in user opening /pricing sees the prices (the landing
// page with the pricing section focused), not their dashboard.
func TestPricingSignedInSeesPrices(t *testing.T) {
	srv := handler.New(openTestDB(t))
	mux := http.NewServeMux()
	mux.HandleFunc("GET /{$}", srv.Home)
	mux.HandleFunc("GET /pricing", srv.Pricing)
	mux.HandleFunc("/login", srv.Login)
	ts := httptest.NewServer(mux)
	defer ts.Close()
	cookie := loginSession(t, ts)
	req, _ := http.NewRequest(http.MethodGet, ts.URL+"/pricing", nil)
	req.AddCookie(cookie)
	resp, err := noRedirectClient().Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(resp.Body)
	if resp.StatusCode != http.StatusOK ||
		!strings.Contains(string(body), "999 جنيه") ||
		!strings.Contains(string(body), "autofocus") {
		t.Fatalf("signed-in GET /pricing = %d, want 200 landing with focused pricing", resp.StatusCode)
	}
	assertPrivateNoStore(t, resp, "signed-in GET /pricing")
}

// Price labels group thousands at every magnitude, not just the
// first separator (1,000,000, never 1000,000).
func TestPricingLabelThousandsSeparators(t *testing.T) {
	for _, tc := range []struct {
		egp  int
		want string
	}{
		{0, "0"},
		{499, "499"},
		{1000, "1,000"},
		{1999, "1,999"},
		{19990, "19,990"},
		{100000, "100,000"},
		{1000000, "1,000,000"},
		{123456789, "123,456,789"},
	} {
		if got := (handler.PricingPlan{MonthlyEGP: tc.egp}).MonthlyLabel(); got != tc.want {
			t.Errorf("MonthlyLabel(%d) = %q, want %q", tc.egp, got, tc.want)
		}
	}
	// AnnualLabel shares formatEGP; pin it directly too (annual is
	// ten months, so 100,000/month labels 1,000,000/year).
	if got := (handler.PricingPlan{MonthlyEGP: 100000}).AnnualLabel(); got != "1,000,000" {
		t.Errorf("AnnualLabel(100000/mo) = %q, want %q", got, "1,000,000")
	}
}

// The create-tenant form preselects the historical 'default' plan:
// it is the first option, then the published tiers in price order.
func TestAdminTenantsPlanOrder(t *testing.T) {
	env := newTenantEnv(t)
	cookie := loginSuperAdmin(t, env.ts)
	status, body := getAdminTenants(t, env.ts, cookie)
	if status != http.StatusOK {
		t.Fatalf("GET /admin/tenants status = %d", status)
	}
	order := []string{`value="default"`, `value="basic"`, `value="pro"`, `value="business"`}
	last := -1
	for _, v := range order {
		i := strings.Index(body, v)
		if i < 0 {
			t.Fatalf("plan option %s missing from admin page", v)
		}
		if i < last {
			t.Fatalf("plan options out of order at %s", v)
		}
		last = i
	}
	for _, label := range []string{"الأساسية", "الاحترافية", "الأعمال"} {
		if !strings.Contains(body, label) {
			t.Errorf("admin page lacks Arabic plan label %q", label)
		}
	}
}
