package handler_test

import (
	"context"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"testing"

	"printflow-go/internal/limits"
	"printflow-go/internal/store"
)

// Instinct evaluation 2026-12-14 (polish #160/#161), finding ب:
// search/filter existed on customers only. Suppliers, treasury
// movements and users now take the same ?q= search, with the query
// preserved in the input and pagination links and an Arabic empty
// state when nothing matches.

func TestSuppliersSearchFiltersAndPaginates(t *testing.T) {
	sqldb := openTestDB(t)
	st := store.NewStore(sqldb, limits.Limits{MaxBranches: 3})
	for i := 1; i <= 21; i++ {
		if _, err := st.AddSupplier(context.Background(), store.Supplier{
			Name: fmt.Sprintf("مورد ورق %02d", i), Phone: "01000000001",
		}); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := st.AddSupplier(context.Background(), store.Supplier{
		Name: "مورد حبر", Phone: "01000000002",
	}); err != nil {
		t.Fatal(err)
	}
	ts := newSuppliersExpensesServer(t, sqldb)
	cookie := loginAs(t, ts, "admin")

	status, body, _ := getCustomers(t, ts, "/suppliers?q="+url.QueryEscape("ورق"), cookie)
	if status != http.StatusOK {
		t.Fatalf("GET /suppliers?q= status = %d; body: %s", status, body)
	}
	if !strings.Contains(body, "مورد ورق 01") || strings.Contains(body, "مورد حبر") {
		t.Fatalf("search must show matching suppliers only; body: %s", body)
	}
	if !strings.Contains(body, `value="ورق"`) {
		t.Fatalf("query must be preserved in the search input; body: %s", body)
	}
	if !strings.Contains(body, "page=2") || !strings.Contains(body, "q=") {
		t.Fatalf("pagination link must preserve q; body: %s", body)
	}

	status, body, _ = getCustomers(t, ts, "/suppliers?q="+url.QueryEscape("مش موجود"), cookie)
	if status != http.StatusOK || !strings.Contains(body, "مفيش موردين مطابقين للبحث ده") {
		t.Fatalf("empty search status = %d, want Arabic empty state; body: %s", status, body)
	}
}

func TestTreasuryMovementSearchFilters(t *testing.T) {
	sqldb := openTestDB(t)
	st := store.NewStore(sqldb, limits.Limits{MaxBranches: 3})
	wallet, err := st.AddWallet(context.Background(), store.Wallet{
		Name: "الخزنة", Kind: "cash",
	})
	if err != nil {
		t.Fatal(err)
	}
	for _, label := range []string{"تحصيل من عميل", "مصروف كهربا"} {
		if _, err := st.AddMovement(context.Background(), wallet.ID, store.Movement{
			Kind: store.MovementIn, Amount: 10000, Label: label,
		}); err != nil {
			t.Fatal(err)
		}
	}
	ts := newTreasuryServer(t, sqldb)
	cookie := loginAs(t, ts, "admin")

	status, body, _ := getCustomers(t, ts, "/treasury?q="+url.QueryEscape("تحصيل"), cookie)
	if status != http.StatusOK {
		t.Fatalf("GET /treasury?q= status = %d; body: %s", status, body)
	}
	if !strings.Contains(body, "تحصيل من عميل") || strings.Contains(body, "مصروف كهربا") {
		t.Fatalf("search must show matching movements only; body: %s", body)
	}
	if !strings.Contains(body, `value="تحصيل"`) {
		t.Fatalf("query must be preserved in the search input; body: %s", body)
	}

	status, body, _ = getCustomers(t, ts, "/treasury?q="+url.QueryEscape("مش موجود"), cookie)
	if status != http.StatusOK || !strings.Contains(body, "مفيش حركات مطابقة للبحث ده") {
		t.Fatalf("empty search status = %d, want Arabic empty state; body: %s", status, body)
	}
}

func TestUsersSearchFilters(t *testing.T) {
	sqldb := openTestDB(t)
	seedRoleUser(t, sqldb, "0123456789abcdef01234562", "workshop1", "workshop")
	ts := newUsersServer(t, sqldb)
	cookie := loginAs(t, ts, "admin")

	status, body, _ := getCustomers(t, ts, "/users?q=workshop1", cookie)
	if status != http.StatusOK {
		t.Fatalf("GET /users?q= status = %d; body: %s", status, body)
	}
	if !strings.Contains(body, "workshop1") {
		t.Fatalf("search must show the matching user; body: %s", body)
	}
	if strings.Contains(body, "<td>admin</td>") {
		t.Fatalf("search must hide non-matching users from the table; body: %s", body)
	}
	if !strings.Contains(body, `value="workshop1"`) {
		t.Fatalf("query must be preserved in the search input; body: %s", body)
	}

	status, body, _ = getCustomers(t, ts, "/users?q=nosuchuser", cookie)
	if status != http.StatusOK || !strings.Contains(body, "مفيش مستخدمين مطابقين للبحث ده") {
		t.Fatalf("empty search status = %d, want Arabic empty state; body: %s", status, body)
	}
}

// Finding د: raw English role ids (owner/employee) showed next to the
// Arabic label, and the switch headings hard-coded stale counts
// (16/30; catalogue is 18/44). Role shows Arabic only; counts render
// from the catalogue. Permission keys stay as small secondary text.
func TestUsersPageArabicRoleAndLiveSwitchCounts(t *testing.T) {
	sqldb := openTestDB(t)
	seedRoleUser(t, sqldb, "0123456789abcdef01234563", "emp9", "employee")
	ts := newUsersServer(t, sqldb)
	cookie := loginAs(t, ts, "admin")

	status, body, _ := getCustomers(t, ts, "/users", cookie)
	if status != http.StatusOK {
		t.Fatalf("GET /users status = %d; body: %s", status, body)
	}
	for _, raw := range []string{"(admin)", "(employee)", "(owner)"} {
		if strings.Contains(body, raw) {
			t.Errorf("users page must not show raw role id %s", raw)
		}
	}
	for _, want := range []string{"أدمن", "موظف", "مفاتيح الشاشات (18)", "مفاتيح العمليات (44)"} {
		if !strings.Contains(body, want) {
			t.Errorf("users page missing %q", want)
		}
	}
}
