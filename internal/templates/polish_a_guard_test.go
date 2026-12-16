package templates

import (
	"strings"
	"testing"

	"printflow-go/static"
)

// UI polish Group A (2026-12-16): four table/form screens whose
// rows were clipped or bloated by in-cell forms.
//  1. activity: the table sized to max-content inside its card
//     (columns clipped behind an internal scroll) and every row
//     duplicated the English action/entity code beside the Arabic
//     label. The table now fits the card (fixed layout, wrapping)
//     and the code survives only as a title attribute.
//  2. suppliers: two full forms lived open in one cell (~340px
//     rows, clipped select, centred labels). They move behind
//     <details> disclosures with start-aligned labels.
//  3. POS settings: the payment-method row was a bare grid
//     paragraph (badge/status crowding) and the wallet select
//     never preselected the linked wallet, always showing
//     «اختار محفظة». Display only: linking logic untouched.
//  4. storefront requests: the pricing form sat open in its cell
//     (huge rows) and badge/date/branch wrapped mid-token. The
//     actions collapse behind <details>; date/branch/badge get
//     no-broken-wrap treatment (bdi + break-word, never nowrap
//     on .badge — the overflow guard bans that).
func TestUIPolishGroupATables(t *testing.T) {
	css := static.StyleCSS

	// 1. Activity: Arabic only, code in title, table fits card.
	for _, dup := range []string{"({{.Action}})", "({{.Entity}})", "({{.Value}})"} {
		if strings.Contains(ActivityHTML, dup) {
			t.Errorf("activity.html still duplicates the English code %s beside the Arabic label", dup)
		}
	}
	for _, want := range []string{
		`<table class="activity-table">`,
		`title="{{.Action}}"`,
		`title="{{.Entity}}"`,
	} {
		if !strings.Contains(ActivityHTML, want) {
			t.Errorf("activity.html missing %q", want)
		}
	}
	for _, want := range []string{
		"body.activity-page .activity-table {",
		"width: 100%;",
		"table-layout: fixed;",
	} {
		if !strings.Contains(css, want) {
			t.Errorf("style.css missing activity fit rule %q", want)
		}
	}

	// 2. Suppliers: forms behind <details>, no 34rem form cell.
	if strings.Contains(css, "min(34rem, 85vw)") {
		t.Error("style.css still caps the suppliers form cell at 34rem (forms must collapse, not widen the table)")
	}
	for _, want := range []string{
		`<details class="supplier-actions" id="supplier-payment-`,
		"<summary>تسجيل دفعة</summary>",
		"<summary>تسجيل إشعار</summary>",
	} {
		if !strings.Contains(SuppliersHTML, want) {
			t.Errorf("suppliers.html missing %q", want)
		}
	}
	// The payment form must sit inside its disclosure, not bare
	// in the cell.
	detailsAt := strings.Index(SuppliersHTML, `<details class="supplier-actions" id="supplier-payment-`)
	paymentAt := strings.Index(SuppliersHTML, `/payment">`)
	if detailsAt < 0 || paymentAt < 0 || paymentAt < detailsAt {
		t.Error("suppliers payment form is not inside the <details> disclosure")
	}
	for _, want := range []string{
		"body.suppliers-page .supplier-actions label { text-align: start; }",
		"body.suppliers-page .supplier-actions select { width: 100%; min-width: 0; }",
	} {
		if !strings.Contains(css, want) {
			t.Errorf("style.css missing suppliers rule %q", want)
		}
	}

	// 3. POS settings: linked wallet preselected, method head row.
	for _, want := range []string{
		`{{$linked := .WalletPublicID}}`,
		`{{if eq .PublicID $linked}} selected{{end}}`,
		`class="pos-form-grid pos-method-form"`,
		`class="pos-method-head"`,
	} {
		if !strings.Contains(POSHTML, want) {
			t.Errorf("pos.html missing %q (linked wallet must preselect in settings)", want)
		}
	}
	if !strings.Contains(css, "body.pos-page .pos-method-head {") {
		t.Error("style.css missing .pos-method-head layout (badge/status crowding)")
	}

	// 4. Storefront requests: collapsible actions, bdi date,
	// badge/date/branch no broken wrap, table in its card.
	for _, want := range []string{
		`<div class="table-wrap" tabindex="0">`,
		`<details class="request-actions-details" id="request-actions-`,
		"<summary>إجراءات الطلب</summary>",
		`<td class="request-date"><bdi>{{.NeededBy}}</bdi></td>`,
		`<td class="request-branch">{{.BranchName}}</td>`,
		`<td class="request-status">`,
	} {
		if !strings.Contains(StorefrontRequestsHTML, want) {
			t.Errorf("storefront_requests.html missing %q", want)
		}
	}
	for _, want := range []string{
		"body.storefront-requests-page .request-date { white-space: nowrap; }",
		// Branch names wrap at spaces (clean), never mid-word;
		// nowrap would spill a long branch name in fixed layout.
		"body.storefront-requests-page .request-branch { overflow-wrap: break-word; }",
		"body.storefront-requests-page .request-status .badge { overflow-wrap: break-word; text-align: start; justify-content: flex-start; }",
	} {
		if !strings.Contains(css, want) {
			t.Errorf("style.css missing storefront rule %q", want)
		}
	}
}
