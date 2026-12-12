package handler_test

import (
	"bytes"
	"database/sql"
	"fmt"
	"io"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"printflow-go/internal/handler"
)

// newEmployeesServer wires the Task 27 routes the way cmd/server/main.go
// does: exact patterns behind RequireCSRF.
func newEmployeesServer(t *testing.T, sqldb *sql.DB) *httptest.Server {
	t.Helper()
	srv := handler.New(sqldb)
	mux := http.NewServeMux()
	mux.HandleFunc("GET /{$}", srv.Home)
	mux.HandleFunc("/login", srv.Login)
	mux.HandleFunc("/logout", srv.Logout)
	mux.HandleFunc("GET /employees", srv.EmployeesList)
	mux.HandleFunc("POST /employees", srv.EmployeeCreate)
	mux.HandleFunc("POST /employees/attendance", srv.AttendanceImportStub)
	ts := httptest.NewServer(srv.RequireCSRF(mux))
	t.Cleanup(ts.Close)
	return ts
}

// postAttendance posts a real multipart form to the attendance stub:
// csrf (empty = omit the field), filename (empty = no file part).
func postAttendance(t *testing.T, ts *httptest.Server, cookie *http.Cookie, csrf, filename string, content []byte) (int, string) {
	t.Helper()
	var buf bytes.Buffer
	mw := multipart.NewWriter(&buf)
	if csrf != "" {
		if err := mw.WriteField("csrf_token", csrf); err != nil {
			t.Fatal(err)
		}
	}
	if filename != "" {
		fw, err := mw.CreateFormFile("file", filename)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := fw.Write(content); err != nil {
			t.Fatal(err)
		}
	}
	if err := mw.Close(); err != nil {
		t.Fatal(err)
	}
	req, _ := http.NewRequest(http.MethodPost, ts.URL+"/employees/attendance", &buf)
	req.Header.Set("Content-Type", mw.FormDataContentType())
	if cookie != nil {
		req.AddCookie(cookie)
	}
	resp, err := noRedirectClient().Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, string(body)
}

func TestEmployeesAnonymousRedirectsToLogin(t *testing.T) {
	sqldb := openTestDB(t)
	ts := newEmployeesServer(t, sqldb)
	status, _, location := getCustomers(t, ts, "/employees", nil)
	if status != http.StatusFound || location != "/login" {
		t.Fatalf("anonymous GET /employees = %d -> %q, want 302 /login", status, location)
	}
}

func TestEmployeeCreateShowsHourlyRate(t *testing.T) {
	sqldb := openTestDB(t)
	ts := newEmployeesServer(t, sqldb)
	cookie := loginAs(t, ts, "admin")

	status, body, _ := getCustomers(t, ts, "/employees", cookie)
	if status != http.StatusOK {
		t.Fatalf("GET /employees status = %d, want 200; body: %s", status, body)
	}
	csrf := extractCSRFToken(t, body)

	status, body, location := postCustomerForm(t, ts, "/employees", url.Values{
		"csrf_token":    {csrf},
		"name":          {"أحمد"},
		"salary":        {"7000"},
		"work_start":    {"09:00"},
		"work_end":      {"17:00"},
		"friday_off":    {"1"},
		"overtime_x1_5": {"1"},
		"grace_minutes": {"15"},
	}, cookie)
	if status != http.StatusSeeOther || location != "/employees" {
		t.Fatalf("create status/location = %d/%q, want 303 /employees; body: %s", status, location, body)
	}

	status, body, _ = getCustomers(t, ts, "/employees", cookie)
	if status != http.StatusOK {
		t.Fatalf("GET after create status = %d; body: %s", status, body)
	}
	for _, want := range []string{"أحمد", "7000.00", "29.17", "09:00", "17:00"} {
		if !strings.Contains(body, want) {
			t.Fatalf("employees list missing %q; body: %s", want, body)
		}
	}
	var salary int64
	var branchID int64
	if err := sqldb.QueryRow(
		"SELECT salary, branch_id FROM employees WHERE name = 'أحمد'",
	).Scan(&salary, &branchID); err != nil {
		t.Fatal(err)
	}
	if salary != 700000 || branchID != 1 {
		t.Fatalf("stored salary/branch = %d/%d, want 700000/1 (session branch)", salary, branchID)
	}
}

func TestEmployeeCreateInvalidIs422(t *testing.T) {
	sqldb := openTestDB(t)
	ts := newEmployeesServer(t, sqldb)
	cookie := loginAs(t, ts, "admin")
	_, body, _ := getCustomers(t, ts, "/employees", cookie)
	csrf := extractCSRFToken(t, body)

	for _, form := range []url.Values{
		{"csrf_token": {csrf}, "name": {"أحمد"}, "salary": {"abc"}},
		{"csrf_token": {csrf}, "name": {"أحمد"}, "salary": {"-5"}},
		{"csrf_token": {csrf}, "name": {"أحمد"}, "salary": {"7000"}, "work_start": {"25:00"}},
		{"csrf_token": {csrf}, "name": {"أحمد"}, "salary": {"7000"}, "work_end": {"5pm"}},
		{"csrf_token": {csrf}, "name": {"أحمد"}, "salary": {"7000"}, "grace_minutes": {"999"}},
		{"csrf_token": {csrf}, "name": {"   "}, "salary": {"7000"}},
	} {
		status, body, _ := postCustomerForm(t, ts, "/employees", form, cookie)
		if status != http.StatusUnprocessableEntity {
			t.Fatalf("invalid create %v status = %d, want 422; body: %s", form, status, body)
		}
	}
	var n int
	if err := sqldb.QueryRow("SELECT COUNT(*) FROM employees").Scan(&n); err != nil {
		t.Fatal(err)
	}
	if n != 0 {
		t.Fatalf("employees = %d, want 0 (invalid creates stored nothing)", n)
	}
}

func TestAttendanceStubMultipart(t *testing.T) {
	sqldb := openTestDB(t)
	ts := newEmployeesServer(t, sqldb)
	cookie := loginAs(t, ts, "admin")
	_, body, _ := getCustomers(t, ts, "/employees", cookie)
	csrf := extractCSRFToken(t, body)

	// Real multipart POST through RequireCSRF: the token lives in the
	// multipart body, so the middleware must parse it (ParseForm alone
	// would 403 every upload).
	status, body := postAttendance(t, ts, cookie, csrf, "attendance.xlsx", []byte("fake-xlsx"))
	if status != http.StatusOK || !strings.Contains(body, "استيراد الحضور قريبًا") {
		t.Fatalf("attendance stub status = %d, want 200 قريبًا; body: %s", status, body)
	}

	// No CSRF token in the multipart body -> 403.
	status, body = postAttendance(t, ts, cookie, "", "attendance.xlsx", []byte("fake-xlsx"))
	if status != http.StatusForbidden {
		t.Fatalf("attendance without CSRF status = %d, want 403; body: %s", status, body)
	}

	// Wrong extension and missing file -> 422 Arabic.
	status, body = postAttendance(t, ts, cookie, csrf, "attendance.txt", []byte("x"))
	if status != http.StatusUnprocessableEntity || !strings.Contains(body, "xlsx") {
		t.Fatalf("attendance .txt status = %d, want 422 naming xlsx; body: %s", status, body)
	}
	status, body = postAttendance(t, ts, cookie, csrf, "", nil)
	if status != http.StatusUnprocessableEntity {
		t.Fatalf("attendance no-file status = %d, want 422; body: %s", status, body)
	}

	// Nothing stored: no attendance table, no employee rows created.
	var tables int
	if err := sqldb.QueryRow(
		"SELECT COUNT(*) FROM sqlite_master WHERE type = 'table' AND name LIKE '%attendance%'",
	).Scan(&tables); err != nil {
		t.Fatal(err)
	}
	if tables != 0 {
		t.Fatalf("attendance tables = %d, want 0 (stub stores nothing)", tables)
	}
}

// TestEmployeeCreateAtLimitIs422: legacy limits cap employees at 10, so
// the 11th create is refused with the Arabic limit message at 422 (not
// the generic 500) and stores nothing (FIX-EMP-LIMIT).
func TestEmployeeCreateAtLimitIs422(t *testing.T) {
	sqldb := openTestDB(t)
	for i := 0; i < 10; i++ {
		if _, err := sqldb.Exec(
			"INSERT INTO employees (public_id, name, salary) VALUES (?, ?, 700000)",
			fmt.Sprintf("emplimit%018d", i), fmt.Sprintf("موظف %d", i),
		); err != nil {
			t.Fatal(err)
		}
	}
	ts := newEmployeesServer(t, sqldb)
	cookie := loginAs(t, ts, "admin")
	_, body, _ := getCustomers(t, ts, "/employees", cookie)
	csrf := extractCSRFToken(t, body)

	status, body, _ := postCustomerForm(t, ts, "/employees", url.Values{
		"csrf_token": {csrf},
		"name":       {"الموظف الحداشر"},
		"salary":     {"7000"},
	}, cookie)
	if status != http.StatusUnprocessableEntity {
		t.Fatalf("11th employee status = %d, want 422; body: %s", status, body)
	}
	if !strings.Contains(body, "وصلت للحد الأقصى لعدد الموظفين (10)") {
		t.Fatalf("11th employee body missing Arabic limit message; body: %s", body)
	}
	var n int
	if err := sqldb.QueryRow("SELECT COUNT(*) FROM employees").Scan(&n); err != nil {
		t.Fatal(err)
	}
	if n != 10 {
		t.Fatalf("employees = %d, want 10 (limit-refused create stored nothing)", n)
	}
}
