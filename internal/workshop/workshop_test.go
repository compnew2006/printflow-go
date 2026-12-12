// Tests for the workshop ↔ management split (MT8).
//
// TDD: written before the implementation (RED first). The boundaries
// under test: one shared six-stage state machine; the workshop moves
// forward one stage only; the designer moves تصميم → طباعة only;
// management moves backward to any earlier stage; the workshop view
// cannot carry pricing (its data struct has no pricing fields); the
// management view shows the price. The same row is the one management
// reads — no second copy, no sync.
package workshop_test

import (
	"context"
	"database/sql"
	"net/http/httptest"
	"strings"
	"testing"

	"printflow-go/internal/workshop"
)

func TestValidTransitionForward(t *testing.T) {
	if !workshop.ValidTransition("تصميم", "طباعة", "workshop") {
		t.Fatal("forward transition rejected")
	}
	if workshop.ValidTransition("طباعة", "تصميم", "workshop") {
		t.Fatal("backward transition allowed for workshop")
	}
	if !workshop.ValidTransition("طباعة", "تصميم", "management") {
		t.Fatal("backward transition rejected for management")
	}
}

func TestValidTransitionEdgeCases(t *testing.T) {
	cases := []struct {
		from, to, role string
		want           bool
	}{
		// Workshop: exactly the next stage, nothing else.
		{"جديد", "تصميم", "workshop", true},
		{"تصميم", "طباعة", "workshop", true},
		{"جاهز للتسليم", "تم التسليم", "workshop", true},
		{"تصميم", "تشطيب", "workshop", false},     // skip-ahead
		{"تصميم", "تصميم", "workshop", false},     // same stage
		{"طباعة", "تصميم", "workshop", false},     // backward
		{"تم التسليم", "جديد", "workshop", false}, // past the end
		// Designer: تصميم → طباعة only (ADR-8).
		{"تصميم", "طباعة", "designer", true},
		{"جديد", "تصميم", "designer", false},
		{"طباعة", "تشطيب", "designer", false},
		{"تصميم", "تشطيب", "designer", false}, // skip-ahead
		{"طباعة", "تصميم", "designer", false}, // backward
		// Management: backward to ANY earlier stage, never forward.
		// The design doc says "الرجوع لمرحلة سابقة" — a previous stage,
		// not "المرحلة السابقة مباشرة" (the immediately previous one):
		// sending work back for rework may jump more than one stage.
		{"طباعة", "تصميم", "management", true},
		{"تشطيب", "تصميم", "management", true},       // skip-back
		{"جاهز للتسليم", "جديد", "management", true}, // all the way back
		{"تم التسليم", "جاهز للتسليم", "management", true},
		{"تصميم", "طباعة", "management", false}, // forward
		{"تصميم", "تصميم", "management", false}, // same stage
		// Admin roles hold every permission (Task 7 ruling), so the
		// state machine must not dead-end them: forward-next and
		// backward-any, like workshop + management combined.
		{"تصميم", "طباعة", "admin", true},
		{"طباعة", "تصميم", "admin", true},
		{"تصميم", "طباعة", "super_admin", true},
		{"طباعة", "تصميم", "super_admin", true},
		{"تصميم", "طباعة", "owner", true},
		{"طباعة", "تصميم", "owner", true},
		{"تصميم", "تشطيب", "admin", false}, // skip-ahead, even for admin
		{"تصميم", "تصميم", "admin", false}, // same stage, even for admin
		// Unknown stage names: false for every role.
		{"تصميم", "مجهولة", "workshop", false},
		{"مجهولة", "طباعة", "workshop", false},
		{"مجهولة", "طباعة", "management", false},
		{"مجهولة", "طباعة", "admin", false},
		// Unknown roles: false (fail closed).
		{"تصميم", "طباعة", "staff", false},
		{"تصميم", "طباعة", "", false},
	}
	for _, c := range cases {
		if got := workshop.ValidTransition(c.from, c.to, c.role); got != c.want {
			t.Errorf("ValidTransition(%q, %q, %q) = %v, want %v", c.from, c.to, c.role, got, c.want)
		}
	}
}

func TestStagesIsTheOneStateMachine(t *testing.T) {
	want := []string{"جديد", "تصميم", "طباعة", "تشطيب", "جاهز للتسليم", "تم التسليم"}
	if len(workshop.Stages) != len(want) {
		t.Fatalf("len(Stages) = %d, want %d", len(workshop.Stages), len(want))
	}
	for i, s := range want {
		if workshop.Stages[i] != s {
			t.Fatalf("Stages[%d] = %q, want %q", i, workshop.Stages[i], s)
		}
	}
}

func TestCanSeePricing(t *testing.T) {
	for _, role := range []string{"management", "admin", "super_admin", "owner"} {
		if !workshop.CanSeePricing(role) {
			t.Fatalf("CanSeePricing(%q) = false, want true", role)
		}
	}
	for _, role := range []string{"workshop", "designer", "staff", ""} {
		if workshop.CanSeePricing(role) {
			t.Fatalf("CanSeePricing(%q) = true, want false", role)
		}
	}
}

// fakeManagementOrder is one order carrying a price of 174000 piasters
// (1740.00 EGP) and a profit of 50000 piasters — the same order both
// views render, so the workshop view must hide what the management
// view shows.
func fakeManagementOrder() workshop.ManagementOrder {
	return workshop.ManagementOrder{
		WorkshopOrder: workshop.WorkshopOrder{
			PublicID:     "ord-00000000000000000001",
			CustomerName: "عميل اختبار",
			Stage:        "تصميم",
			Stages:       workshop.Stages,
			Machine:      "ماكينة 1",
			Assignee:     "أحمد",
			DeliveryDate: "2026-12-20",
			Paid:         false,
		},
		PricePiasters:  174000,
		ProfitPiasters: 50000,
	}
}

func TestWorkshopViewHidesPricing(t *testing.T) {
	order := fakeManagementOrder()
	rec := httptest.NewRecorder()
	if err := workshop.RenderWorkshop(rec, order.WorkshopOrder); err != nil {
		t.Fatal(err)
	}
	body := rec.Body.String()
	// The workshop projection carries no price at all, so the rendered
	// page cannot contain the price digits or any profit wording.
	if strings.Contains(body, "1740") {
		t.Fatal("workshop view leaks the price (contains 1740)")
	}
	if strings.Contains(body, "500.00") {
		t.Fatal("workshop view leaks the profit amount (contains 500.00)")
	}
	if strings.Contains(body, "الربح") {
		t.Fatal("workshop view leaks profit wording (contains الربح)")
	}
	// Sanity: the view does render the work itself.
	for _, want := range []string{"تصميم", "ماكينة 1", "أحمد", "غير مدفوع"} {
		if !strings.Contains(body, want) {
			t.Fatalf("workshop view missing %q; body: %s", want, body)
		}
	}
}

func TestManagementViewShowsPricing(t *testing.T) {
	order := fakeManagementOrder()
	rec := httptest.NewRecorder()
	if err := workshop.RenderManagement(rec, order); err != nil {
		t.Fatal(err)
	}
	body := rec.Body.String()
	if !strings.Contains(body, "1740") {
		t.Fatalf("management view hides the price; body: %s", body)
	}
	if !strings.Contains(body, "الربح") {
		t.Fatalf("management view hides the profit; body: %s", body)
	}
	if !strings.Contains(body, "500.00") {
		t.Fatalf("management view hides the profit amount; body: %s", body)
	}
}

// fakeStore is a minimal in-memory OrderStageStore for the store
// contract test.
type fakeStore struct {
	stages   map[string]string
	setCalls []setCall
}

type setCall struct {
	publicID string
	stage    string
	byUser   int64
}

func (f *fakeStore) GetOrderStage(ctx context.Context, publicID string) (string, error) {
	stage, ok := f.stages[publicID]
	if !ok {
		return "", sql.ErrNoRows
	}
	return stage, nil
}

func (f *fakeStore) SetStage(ctx context.Context, publicID, stage string, byUser int64) error {
	if _, ok := f.stages[publicID]; !ok {
		return sql.ErrNoRows
	}
	f.stages[publicID] = stage
	f.setCalls = append(f.setCalls, setCall{publicID: publicID, stage: stage, byUser: byUser})
	return nil
}

func TestStageTransitionVisibleToManagement(t *testing.T) {
	store := &fakeStore{stages: map[string]string{"ord-00000000000000000001": "تصميم"}}
	ctx := context.Background()
	if err := store.SetStage(ctx, "ord-00000000000000000001", "طباعة", 7); err != nil {
		t.Fatal(err)
	}
	// The same row management reads now shows the new stage — no
	// second copy, no sync, no delay.
	stage, err := store.GetOrderStage(ctx, "ord-00000000000000000001")
	if err != nil {
		t.Fatal(err)
	}
	if stage != "طباعة" {
		t.Fatalf("GetOrderStage after SetStage = %q, want طباعة", stage)
	}
	if len(store.setCalls) != 1 || store.setCalls[0].byUser != 7 {
		t.Fatalf("SetStage calls = %+v, want one call by user 7", store.setCalls)
	}
}
