// Package workshop is the workshop ↔ management split (MT8): one
// order, two role-based views, and the ONE shared six-stage state
// machine (design doc §و + ADR-8).
//
//   - Stages is the only state machine in the codebase. Task 26's
//     tracking list, the workshop view, the designer view and the
//     management view all read it from here — no second copy anywhere.
//   - ValidTransition is the only move rule: the workshop moves forward
//     to exactly the next stage; the designer moves تصميم → طباعة only;
//     management moves backward to any earlier stage; admins move
//     either way. Anything else is false.
//   - CanSeePricing is the only pricing-visibility rule: false for the
//     workshop and the designer, true for management/admin/owner.
//   - The workshop view cannot leak pricing: WorkshopOrder has NO
//     pricing fields at all — not even zero-valued ones — so a template
//     bug has nothing to leak. ManagementOrder is the same order plus
//     the pricing fields.
//
// The store interface is implemented against the real orders table by
// Task 26; the tests here (and the handler tests) use a fake store.
// TransitionHandler lives in internal/handler and publishes nothing
// to SSE — the Stage 6 Task L2 publish call lands there later, not here.
package workshop

import (
	"context"
	"fmt"
	"html/template"
	"net/http"

	"printflow-go/internal/auth"
	"printflow-go/internal/templates"
)

// Stages is the one shared state machine: the six stages of a work
// order, in order. No second copy exists anywhere.
var Stages = []string{"جديد", "تصميم", "طباعة", "تشطيب", "جاهز للتسليم", "تم التسليم"}

// stageIndex returns the position of stage in Stages, or -1 when the
// stage name is unknown.
func stageIndex(stage string) int {
	for i, s := range Stages {
		if s == stage {
			return i
		}
	}
	return -1
}

// isPrivilegedRole reports whether role may move a stage either way:
// the admin roles (Task 7: they hold every permission) and "owner",
// named alongside them in the brief's CanSeePricing. "owner" is not
// a stored role in the design doc — it is handled here, in the pure
// state machine, so the machine never dead-ends a privileged user;
// auth.HasPermission stays fail-closed for it until Task 32 defines
// the role (see permissions.go).
func isPrivilegedRole(role string) bool {
	return auth.IsAdminRole(role) || role == "owner"
}

// ValidTransition reports whether role may move an order from stage
// from to stage to.
//
//   - workshop: forward to exactly the next stage only — no
//     skip-ahead, no same-stage, no backward.
//   - designer (ADR-8): forward تصميم → طباعة only — the designer
//     owns the تصميم stage and marks design done; nothing else.
//   - management: backward to ANY earlier stage. The design doc says
//     "الرجوع لمرحلة سابقة" — a previous stage, not "المرحلة السابقة
//     مباشرة" (the immediately previous one): sending work back for
//     rework may jump more than one stage (تشطيب → تصميم for a design
//     fix). Management never moves forward — advancing the work is
//     the workshop's (or the designer's) job.
//   - admin / super_admin / owner: forward-next or backward-any,
//     like workshop + management combined — otherwise the admin's
//     workshop.transition key (Task 7: admins hold every permission)
//     would be dead.
//   - Unknown stage names are false for every role; unknown roles
//     are false for every move (fail closed).
func ValidTransition(from, to, role string) bool {
	fromIdx, toIdx := stageIndex(from), stageIndex(to)
	if fromIdx < 0 || toIdx < 0 {
		return false
	}
	switch {
	case isPrivilegedRole(role):
		return toIdx == fromIdx+1 || toIdx < fromIdx
	case role == "workshop":
		return toIdx == fromIdx+1
	case role == "designer":
		return from == "تصميم" && to == "طباعة"
	case role == "management":
		return toIdx < fromIdx
	default:
		return false
	}
}

// CanSeePricing reports whether role may see prices, profit and
// payments: true for management, admin, super_admin and owner; false
// for the workshop and the designer (exactly like the workshop) and
// for every other role.
func CanSeePricing(role string) bool {
	switch role {
	case "management", "admin", "super_admin", "owner":
		return true
	default:
		return false
	}
}

// OrderStageStore is the store behind the stage-transition endpoint.
// Task 26 implements it against the real orders table; the MT8 tests
// use a fake.
//
// ready_for_delivery: NOT part of this interface. The flag rises when
// the stage becomes جاهز للتسليم (design doc §و) and lives on the real
// orders row, so Task 26's SetStage implementation sets it when the
// new stage is جاهز للتسليم — and clears it when a management
// backward move leaves جاهز للتسليم. MT8 invents no column for it:
// no orders table exists yet in Stage 1A.
type OrderStageStore interface {
	GetOrderStage(ctx context.Context, publicID string) (stage string, err error)
	SetStage(ctx context.Context, publicID, stage string, byUser int64) error
}

// WorkshopOrder is the data the workshop template receives. It has NO
// pricing fields at all — the template receives no price, no profit
// and no payment amounts — so a template bug cannot leak them: there
// is nothing to leak. Paid is a flag only (مدفوع/غير مدفوع), never an
// amount, per the design doc: payment status shows to the workshop as
// a flag with no numbers.
type WorkshopOrder struct {
	PublicID     string
	CustomerName string
	Stage        string
	Stages       []string
	Machine      string
	Assignee     string
	DeliveryDate string
	Paid         bool
}

// ManagementOrder is the management view of the same order: the
// workshop fields plus the pricing fields. Management sees everything,
// stages included.
type ManagementOrder struct {
	WorkshopOrder
	PricePiasters  int64
	ProfitPiasters int64
}

// piasters formats an amount in piasters as Egyptian pounds with two
// decimals ("1740.00" for 174000 piasters). No thousands separator, so
// the digits stay searchable in tests and on the page.
func piasters(p int64) string {
	return fmt.Sprintf("%.2f", float64(p)/100)
}

var workshopTemplate = template.Must(template.New("workshop").Parse(templates.WorkshopHTML))

var managementTemplate = template.Must(template.New("management").Funcs(template.FuncMap{
	"piasters": piasters,
}).Parse(templates.ManagementHTML))

// RenderWorkshop renders the workshop view of order: stages, machine
// and assignee only — never prices, profit or payments. The order is
// passed as a WorkshopOrder, which cannot carry pricing.
func RenderWorkshop(w http.ResponseWriter, order WorkshopOrder) error {
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	return workshopTemplate.Execute(w, order)
}

// RenderManagement renders the management view of order: the workshop
// fields plus price and profit. Callers must have checked
// CanSeePricing(role) — or, in production, the management.pricing.view
// permission — before calling this: rendering is not a permission
// check.
func RenderManagement(w http.ResponseWriter, order ManagementOrder) error {
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	return managementTemplate.Execute(w, order)
}
