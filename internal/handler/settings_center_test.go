package handler_test

import (
	"database/sql"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"printflow-go/internal/handler"
	"printflow-go/internal/notify"
)

func newSettingsCenterServer(t *testing.T, sqldb *sql.DB, n notify.Notifier) (*handler.Server, *httptest.Server) {
	t.Helper()
	srv := handler.New(sqldb)
	if n != nil {
		srv.Notifier = n
	}
	mux := http.NewServeMux()
	mux.HandleFunc("/login", srv.Login)
	mux.HandleFunc("/logout", srv.Logout)
	mux.HandleFunc("GET /settings", srv.OrgSettingsPage)
	mux.HandleFunc("GET /settings/center", srv.SettingsCenterPage)
	mux.HandleFunc("GET /settings/setup", srv.SettingsSetupPage)
	mux.HandleFunc("GET /settings/numbering", srv.SettingsNumberingPage)
	mux.HandleFunc("POST /settings/numbering", srv.SettingsNumberingUpdate)
	mux.HandleFunc("GET /settings/whatsapp-templates", srv.SettingsWhatsAppTemplatesPage)
	mux.HandleFunc("POST /settings/whatsapp-templates", srv.SettingsWhatsAppTemplateCreate)
	mux.HandleFunc("POST /settings/whatsapp-templates/{publicID}", srv.SettingsWhatsAppTemplateUpdate)
	mux.HandleFunc("POST /settings/whatsapp-templates/{publicID}/delete", srv.SettingsWhatsAppTemplateDelete)
	mux.HandleFunc("GET /settings/appearance", srv.SettingsAppearancePage)
	mux.HandleFunc("POST /settings/appearance", srv.SettingsAppearanceUpdate)
	mux.HandleFunc("GET /settings/branches", srv.SettingsBranchesPage)
	mux.HandleFunc("POST /settings/branches", srv.SettingsBranchCreate)
	mux.HandleFunc("POST /settings/branches/{publicID}", srv.SettingsBranchUpdate)
	mux.HandleFunc("POST /settings/branches/{publicID}/delete", srv.SettingsBranchDelete)
	mux.HandleFunc("GET /follow-ups", srv.FollowUpsPage)
	mux.HandleFunc("POST /follow-ups/chase", srv.FollowUpChase)
	ts := httptest.NewServer(srv.RequireCSRF(mux))
	t.Cleanup(ts.Close)
	return srv, ts
}

// Hub links the existing org/users/activity/backup screens plus the
// new sections; employee is refused; setup wizard shows progress.
func TestSettingsCenterHubSetupAndGates(t *testing.T) {
	sqldb := openTestDB(t)
	seedRoleUser(t, sqldb, "0123456789abcdef01234581", "mgr-center", "management")
	seedRoleUser(t, sqldb, "0123456789abcdef01234582", "emp-center", "employee")
	_, ts := newSettingsCenterServer(t, sqldb, nil)

	emp := loginAs(t, ts, "emp-center")
	if status, _, _ := getCustomers(t, ts, "/settings/center", emp); status != http.StatusForbidden {
		t.Fatalf("employee GET /settings/center = %d, want 403", status)
	}
	mgr := loginAs(t, ts, "mgr-center")
	status, body, _ := getCustomers(t, ts, "/settings/center", mgr)
	if status != http.StatusOK {
		t.Fatalf("GET /settings/center = %d; body: %s", status, body)
	}
	assertNoInline(t, body)
	for _, want := range []string{
		`href="/settings"`, `href="/users"`, `href="/activity"`, `href="/admin/backup"`,
		`href="/settings/setup"`, `href="/settings/numbering"`,
		`href="/settings/whatsapp-templates"`, `href="/settings/appearance"`,
		`href="/settings/branches"`,
	} {
		if !strings.Contains(body, want) {
			t.Fatalf("hub missing link %s; body: %s", want, body)
		}
	}
	status, body, _ = getCustomers(t, ts, "/settings/setup", mgr)
	if status != http.StatusOK || !strings.Contains(body, "%") || !strings.Contains(body, "بيانات المنظمة") {
		t.Fatalf("setup wizard = %d; body: %s", status, body)
	}
}

// Numbering + appearance POSTs persist and re-render; bad input 422.
func TestSettingsNumberingAndAppearancePages(t *testing.T) {
	sqldb := openTestDB(t)
	seedRoleUser(t, sqldb, "0123456789abcdef01234583", "mgr-num", "management")
	_, ts := newSettingsCenterServer(t, sqldb, nil)
	mgr := loginAs(t, ts, "mgr-num")

	_, body, _ := getCustomers(t, ts, "/settings/numbering", mgr)
	csrf := extractCSRFToken(t, body)
	status, body, location := postCustomerForm(t, ts, "/settings/numbering", url.Values{
		"csrf_token": {csrf}, "invoice_prefix": {"INV-"}, "invoice_next": {"100"},
		"quote_prefix": {"Q-"}, "quote_next": {"50"},
	}, mgr)
	if status != http.StatusSeeOther || location != "/settings/numbering?saved=1" {
		t.Fatalf("numbering save = %d -> %q; body: %s", status, location, body)
	}
	_, body, _ = getCustomers(t, ts, "/settings/numbering", mgr)
	if !strings.Contains(body, "INV-100") || !strings.Contains(body, "Q-50") {
		t.Fatalf("numbering page missing preview; body: %s", body)
	}
	if status, _, _ := postCustomerForm(t, ts, "/settings/numbering", url.Values{
		"csrf_token": {csrf}, "invoice_prefix": {"INV-"}, "invoice_next": {"0"},
		"quote_prefix": {"Q-"}, "quote_next": {"50"},
	}, mgr); status != http.StatusUnprocessableEntity {
		t.Fatalf("invoice_next=0 = %d, want 422", status)
	}

	_, body, _ = getCustomers(t, ts, "/settings/appearance", mgr)
	csrf = extractCSRFToken(t, body)
	status, _, location = postCustomerForm(t, ts, "/settings/appearance", url.Values{
		"csrf_token": {csrf}, "theme_default": {"dark"},
	}, mgr)
	if status != http.StatusSeeOther || location != "/settings/appearance?saved=1" {
		t.Fatalf("appearance save = %d -> %q", status, location)
	}
	_, body, _ = getCustomers(t, ts, "/settings/appearance", mgr)
	if !strings.Contains(body, `value="dark" selected`) && !strings.Contains(body, `value="dark" checked`) {
		t.Fatalf("appearance page does not show stored dark; body: %s", body)
	}
}

// Branches + WhatsApp templates CRUD over HTTP, and an edited
// invoice_reminder template is what the follow-up chase sends.
func TestSettingsBranchesTemplatesAndFollowUpUse(t *testing.T) {
	sqldb := openTestDB(t)
	seedRoleUser(t, sqldb, "0123456789abcdef01234584", "mgr-br", "management")
	// Overdue finalised invoice for the chase (finalised 10 days ago
	// via activity row, still owing).
	for _, stmt := range []string{
		`INSERT INTO customers (public_id, name, phone) VALUES ('custcenter00000000000001', 'عميل المركز', '01001234567')`,
		`INSERT INTO invoices (public_id, number, customer_id, status, created_by, branch_id)
		 VALUES ('invcenter000000000000001', '7', 1, 'finalised', 1, 1)`,
		`INSERT INTO invoice_lines (invoice_id, label, qty, unit_price, line_total, branch_id)
		 VALUES (1, 'كروت', 1, 100000, 100000, 1)`,
		`INSERT INTO activity_log (public_id, user_id, action, entity, entity_public_id, branch_id, created_at)
		 VALUES ('actcenter000000000000001', 1, 'invoice.finalise', 'invoice', 'invcenter000000000000001', 1,
		         strftime('%Y-%m-%dT%H:%M:%fZ', 'now', '-10 days'))`,
	} {
		if _, err := sqldb.Exec(stmt); err != nil {
			t.Fatalf("seed %q: %v", stmt, err)
		}
	}
	fake := &notify.LogNotifier{}
	_, ts := newSettingsCenterServer(t, sqldb, fake)
	mgr := loginAs(t, ts, "mgr-br")

	// Branches: create, see it, rename it, delete an unused one.
	_, body, _ := getCustomers(t, ts, "/settings/branches", mgr)
	csrf := extractCSRFToken(t, body)
	if !strings.Contains(body, "الفرع الرئيسي") {
		t.Fatalf("branches page missing default branch; body: %s", body)
	}
	status, body, _ := postCustomerForm(t, ts, "/settings/branches", url.Values{
		"csrf_token": {csrf}, "name": {"فرع قنا"}, "address": {"شارع الجمهورية"}, "phone": {"01012345678"},
	}, mgr)
	if status != http.StatusSeeOther {
		t.Fatalf("branch create = %d; body: %s", status, body)
	}
	_, body, _ = getCustomers(t, ts, "/settings/branches", mgr)
	if !strings.Contains(body, "فرع قنا") || !strings.Contains(body, "01012345678") {
		t.Fatalf("created branch not listed; body: %s", body)
	}
	var branchPublicID string
	if err := sqldb.QueryRow(`SELECT public_id FROM branches WHERE name = 'فرع قنا'`).Scan(&branchPublicID); err != nil {
		t.Fatal(err)
	}
	csrf = extractCSRFToken(t, body)
	status, _, _ = postCustomerForm(t, ts, "/settings/branches/"+branchPublicID, url.Values{
		"csrf_token": {csrf}, "name": {"فرع قنا الجديد"}, "address": {""}, "phone": {""},
	}, mgr)
	if status != http.StatusSeeOther {
		t.Fatalf("branch update = %d", status)
	}
	_, body, _ = getCustomers(t, ts, "/settings/branches", mgr)
	csrf = extractCSRFToken(t, body)
	status, _, _ = postCustomerForm(t, ts, "/settings/branches/"+branchPublicID+"/delete", url.Values{
		"csrf_token": {csrf},
	}, mgr)
	if status != http.StatusSeeOther {
		t.Fatalf("branch delete = %d", status)
	}
	_, body, _ = getCustomers(t, ts, "/settings/branches", mgr)
	if strings.Contains(body, "فرع قنا الجديد") {
		t.Fatalf("deleted branch still listed; body: %s", body)
	}

	// Templates: edit invoice_reminder, then chase uses the edited body.
	_, body, _ = getCustomers(t, ts, "/settings/whatsapp-templates", mgr)
	if !strings.Contains(body, "invoice_reminder") {
		t.Fatalf("templates page missing seeded reminder; body: %s", body)
	}
	var tplPublicID string
	if err := sqldb.QueryRow(`SELECT public_id FROM whatsapp_templates WHERE code = 'invoice_reminder'`).Scan(&tplPublicID); err != nil {
		t.Fatal(err)
	}
	csrf = extractCSRFToken(t, body)
	status, body, _ = postCustomerForm(t, ts, "/settings/whatsapp-templates/"+tplPublicID, url.Values{
		"csrf_token": {csrf}, "code": {"invoice_reminder"}, "name": {"تذكير فاتورة"},
		"body": {"يا {customer_name} فاتورتك {invoice_number} مستحقة {total}"}, "active": {"1"},
	}, mgr)
	if status != http.StatusSeeOther {
		t.Fatalf("template update = %d; body: %s", status, body)
	}
	_, body, _ = getCustomers(t, ts, "/follow-ups", mgr)
	csrf = extractCSRFToken(t, body)
	status, body, _ = postCustomerForm(t, ts, "/follow-ups/chase", url.Values{
		"csrf_token": {csrf}, "kind": {"invoice"}, "public_id": {"invcenter000000000000001"},
	}, mgr)
	if status != http.StatusSeeOther {
		t.Fatalf("chase = %d; body: %s", status, body)
	}
	msgs := fake.Snapshot()
	if len(msgs) != 1 || !strings.Contains(msgs[0].Text, "يا عميل المركز فاتورتك 7 مستحقة") {
		t.Fatalf("chase messages = %+v, want edited template text", msgs)
	}
}
