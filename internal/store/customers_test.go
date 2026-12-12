package store_test

import (
	"context"
	"database/sql"
	"strings"
	"testing"

	"printflow-go/internal/limits"
	"printflow-go/internal/store"
)

// customerStore returns a Store over tenantDB with the given customers
// limit in its limits snapshot (the shared newStore harness only sets
// MaxBranches, which would leave MaxCustomers at 0 and refuse every
// customer).
func customerStore(t *testing.T, tenantDB *sql.DB, maxCustomers int) *store.Store {
	t.Helper()
	return store.NewStore(tenantDB, limits.Limits{MaxBranches: 3, MaxCustomers: maxCustomers})
}

func mustAddCustomer(t *testing.T, s *store.Store, c store.Customer) store.Customer {
	t.Helper()
	got, err := s.AddCustomer(context.Background(), c)
	if err != nil {
		t.Fatalf("AddCustomer(%+v): %v", c, err)
	}
	return got
}

// TestSearchCustomersFilters is the brief's acceptance test (audit B2:
// the demo's customer search ignored the query — ?q=كافيه still returned
// all 15 rows). The search must actually filter.
func TestSearchCustomersFilters(t *testing.T) {
	ctx := context.Background()
	s := customerStore(t, openTenantDB(t), 500)
	mustAddCustomer(t, s, store.Customer{Name: "كافيه روستري", Phone: "01276543210"})
	mustAddCustomer(t, s, store.Customer{Name: "مطبعة الفجر", Phone: "01000000000"})
	got, n, err := s.SearchCustomers(ctx, store.BranchScope{CrossBranch: true}, "كافيه", 20, 0)
	if err != nil || n != 1 || len(got) != 1 || got[0].Name != "كافيه روستري" {
		t.Fatalf("got n=%d %+v err=%v", n, got, err)
	}
}

// TestSearchCustomersByPhoneFragment: the query matches phone as well as
// name, as a substring.
func TestSearchCustomersByPhoneFragment(t *testing.T) {
	ctx := context.Background()
	s := customerStore(t, openTenantDB(t), 500)
	mustAddCustomer(t, s, store.Customer{Name: "كافيه روستري", Phone: "01276543210"})
	mustAddCustomer(t, s, store.Customer{Name: "مطبعة الفجر", Phone: "01000000000"})
	got, n, err := s.SearchCustomers(ctx, store.BranchScope{CrossBranch: true}, "7654", 20, 0)
	if err != nil || n != 1 || len(got) != 1 || got[0].Phone != "01276543210" {
		t.Fatalf("got n=%d %+v err=%v", n, got, err)
	}
}

// TestSearchCustomersEscapesWildcards: %, _ and \ in the query are
// literal characters, not LIKE wildcards — searching "%" must not match
// everything.
func TestSearchCustomersEscapesWildcards(t *testing.T) {
	ctx := context.Background()
	s := customerStore(t, openTenantDB(t), 500)
	mustAddCustomer(t, s, store.Customer{Name: "كافيه روستري", Phone: "01276543210"})
	mustAddCustomer(t, s, store.Customer{Name: "مطبعة الفجر", Phone: "01000000000"})
	for _, q := range []string{"%", "_", `\`, "%%"} {
		got, n, err := s.SearchCustomers(ctx, store.BranchScope{CrossBranch: true}, q, 20, 0)
		if err != nil || n != 0 || len(got) != 0 {
			t.Fatalf("q=%q: got n=%d %+v err=%v, want no matches", q, n, got, err)
		}
	}
	// A literal % in a name is still findable by searching for it.
	mustAddCustomer(t, s, store.Customer{Name: "خصم 50% دائم", Phone: "01111111111"})
	got, n, err := s.SearchCustomers(ctx, store.BranchScope{CrossBranch: true}, "50%", 20, 0)
	if err != nil || n != 1 || len(got) != 1 || got[0].Name != "خصم 50% دائم" {
		t.Fatalf("q=50%%: got n=%d %+v err=%v", n, got, err)
	}
}

// TestSearchCustomersEmptyQueryPaginates: empty q returns all customers,
// paginated, with the total count independent of the page size.
func TestSearchCustomersEmptyQueryPaginates(t *testing.T) {
	ctx := context.Background()
	s := customerStore(t, openTenantDB(t), 500)
	for _, name := range []string{"عميل أ", "عميل ب", "عميل ج"} {
		mustAddCustomer(t, s, store.Customer{Name: name})
	}
	page1, n, err := s.SearchCustomers(ctx, store.BranchScope{CrossBranch: true}, "", 2, 0)
	if err != nil || n != 3 || len(page1) != 2 {
		t.Fatalf("page1: got n=%d len=%d err=%v", n, len(page1), err)
	}
	page2, n, err := s.SearchCustomers(ctx, store.BranchScope{CrossBranch: true}, "", 2, 2)
	if err != nil || n != 3 || len(page2) != 1 {
		t.Fatalf("page2: got n=%d len=%d err=%v", n, len(page2), err)
	}
	if page1[0].ID == page2[0].ID || page1[1].ID == page2[0].ID {
		t.Fatalf("pages overlap: %+v vs %+v", page1, page2)
	}
	// Whitespace-only q behaves as empty.
	got, n, err := s.SearchCustomers(ctx, store.BranchScope{CrossBranch: true}, "   ", 20, 0)
	if err != nil || n != 3 || len(got) != 3 {
		t.Fatalf("blank q: got n=%d len=%d err=%v", n, len(got), err)
	}
}

// TestAddCustomerRefusedAtLimit: AddCustomer checks the tenant customers
// limit first and refuses with the limit's Arabic error once full.
func TestAddCustomerRefusedAtLimit(t *testing.T) {
	ctx := context.Background()
	s := customerStore(t, openTenantDB(t), 2)
	mustAddCustomer(t, s, store.Customer{Name: "عميل أ"})
	mustAddCustomer(t, s, store.Customer{Name: "عميل ب"})
	_, err := s.AddCustomer(ctx, store.Customer{Name: "عميل ج"})
	if err == nil {
		t.Fatal("third customer accepted past the limit of 2")
	}
	if !strings.Contains(err.Error(), "عدد العملاء") || !strings.Contains(err.Error(), "(2)") {
		t.Fatalf("error = %q, want the Arabic customers-limit error", err)
	}
	_, n, err := s.SearchCustomers(ctx, store.BranchScope{CrossBranch: true}, "", 20, 0)
	if err != nil || n != 2 {
		t.Fatalf("after refusal: n=%d err=%v, want 2 stored", n, err)
	}
}

// TestAddCustomerValidationAndStorage: an empty/blank name is refused;
// name and phone are trimmed and stored as given (phone optional, no
// invented format rules); the returned customer carries its id, a
// 24-hex public id, its balance in piasters and created_at.
func TestAddCustomerValidationAndStorage(t *testing.T) {
	ctx := context.Background()
	s := customerStore(t, openTenantDB(t), 500)
	if _, err := s.AddCustomer(ctx, store.Customer{Name: "   ", Phone: "01000000000"}); err == nil {
		t.Fatal("blank name accepted")
	}
	got := mustAddCustomer(t, s, store.Customer{Name: "  كافيه روستري  ", Phone: " 01276543210 ", Balance: 6027000})
	if got.ID == 0 || len(got.PublicID) != 24 || got.CreatedAt == "" {
		t.Fatalf("returned customer missing id/public_id/created_at: %+v", got)
	}
	if got.Name != "كافيه روستري" || got.Phone != "01276543210" || got.Balance != 6027000 {
		t.Fatalf("stored customer = %+v, want trimmed name/phone and balance 6027000", got)
	}
	// Phone is optional.
	noPhone := mustAddCustomer(t, s, store.Customer{Name: "عميل بدون هاتف"})
	if noPhone.Phone != "" {
		t.Fatalf("phone = %q, want empty", noPhone.Phone)
	}
}
