package handler_test

import (
	"database/sql"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strconv"
	"strings"
	"testing"

	"printflow-go/internal/handler"
)

func newCountersServer(t *testing.T, sqldb *sql.DB) *httptest.Server {
	t.Helper()
	srv := handler.New(sqldb)
	mux := http.NewServeMux()
	mux.HandleFunc("GET /{$}", srv.Home)
	mux.HandleFunc("/login", srv.Login)
	mux.HandleFunc("/logout", srv.Logout)
	mux.HandleFunc("GET /counters", srv.CountersList)
	mux.HandleFunc("POST /counters", srv.CounterCreate)
	ts := httptest.NewServer(srv.RequireCSRF(mux))
	t.Cleanup(ts.Close)
	return ts
}

func TestCountersAnonymousRedirectsToLogin(t *testing.T) {
	ts := newCountersServer(t, openTestDB(t))
	status, _, location := getCustomers(t, ts, "/counters", nil)
	if status != http.StatusFound || location != "/login" {
		t.Fatalf("anonymous GET /counters = %d -> %q, want 302 /login", status, location)
	}
}

func TestCountersDropdownAndRecordFlow(t *testing.T) {
	sqldb := openTestDB(t)
	ts := newCountersServer(t, sqldb)
	cookie := loginAs(t, ts, "admin")

	status, body, _ := getCustomers(t, ts, "/counters", cookie)
	if status != http.StatusOK {
		t.Fatalf("GET /counters status = %d; body: %s", status, body)
	}
	// Audit B4: dropdown must carry all 4 seeded machines, never empty.
	for _, name := range []string{"GTO 52", "Kord 64", "SM74", "SM102"} {
		if !strings.Contains(body, name) {
			t.Fatalf("counters page missing machine %q; body: %s", name, body)
		}
	}
	csrf := extractCSRFToken(t, body)
	var machineID int64
	if err := sqldb.QueryRow("SELECT id FROM machines WHERE name = 'SM102'").Scan(&machineID); err != nil {
		t.Fatal(err)
	}
	mid := strconv.FormatInt(machineID, 10)

	// Valid reading -> PRG.
	status, body, location := postCustomerForm(t, ts, "/counters", url.Values{
		"csrf_token": {csrf}, "machine_id": {mid},
		"counter_value": {"1000"}, "waste_sheets": {"10"},
	}, cookie)
	if status != http.StatusSeeOther || location != "/counters" {
		t.Fatalf("create = %d/%q, want 303 /counters; body: %s", status, location, body)
	}
	// Second reading -> appears with delta 500.
	status, body, _ = postCustomerForm(t, ts, "/counters", url.Values{
		"csrf_token": {csrf}, "machine_id": {mid},
		"counter_value": {"1500"}, "waste_sheets": {"5"},
	}, cookie)
	if status != http.StatusSeeOther {
		t.Fatalf("second create status = %d; body: %s", status, body)
	}
	status, body, _ = getCustomers(t, ts, "/counters", cookie)
	if status != http.StatusOK {
		t.Fatalf("GET after create status = %d; body: %s", status, body)
	}
	for _, want := range []string{"1500", "1000", "500"} {
		if !strings.Contains(body, want) {
			t.Fatalf("counters list missing %q (value/delta); body: %s", want, body)
		}
	}

	// Decreasing POST -> 422 Arabic, nothing stored.
	status, body, _ = postCustomerForm(t, ts, "/counters", url.Values{
		"csrf_token": {csrf}, "machine_id": {mid},
		"counter_value": {"1499"}, "waste_sheets": {"0"},
	}, cookie)
	if status != http.StatusUnprocessableEntity || !strings.Contains(body, "العداد") {
		t.Fatalf("decreasing POST = %d, want 422 Arabic; body: %s", status, body)
	}
	// Unknown machine, negative waste, non-numeric -> 422.
	for _, form := range []url.Values{
		{"csrf_token": {csrf}, "machine_id": {"99999"}, "counter_value": {"2000"}, "waste_sheets": {"0"}},
		{"csrf_token": {csrf}, "machine_id": {mid}, "counter_value": {"2000"}, "waste_sheets": {"-1"}},
		{"csrf_token": {csrf}, "machine_id": {mid}, "counter_value": {"abc"}, "waste_sheets": {"0"}},
		{"csrf_token": {csrf}, "machine_id": {mid}, "counter_value": {"-5"}, "waste_sheets": {"0"}},
	} {
		status, body, _ = postCustomerForm(t, ts, "/counters", form, cookie)
		if status != http.StatusUnprocessableEntity {
			t.Fatalf("invalid POST %v status = %d, want 422; body: %s", form, status, body)
		}
	}
	var n int
	if err := sqldb.QueryRow("SELECT COUNT(*) FROM machine_counters").Scan(&n); err != nil {
		t.Fatal(err)
	}
	if n != 2 {
		t.Fatalf("rows = %d, want 2 (invalid posts stored nothing)", n)
	}
	// No CSRF -> 403.
	status, _, _ = postCustomerForm(t, ts, "/counters", url.Values{
		"machine_id": {mid}, "counter_value": {"2000"}, "waste_sheets": {"0"},
	}, cookie)
	if status != http.StatusForbidden {
		t.Fatalf("POST without CSRF status = %d, want 403", status)
	}
}
