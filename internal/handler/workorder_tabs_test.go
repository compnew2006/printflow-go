package handler_test

import (
	"io"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"testing"

	"printflow-go/internal/money"
	"printflow-go/internal/pricing"
)

// Task 21: all 11 tabs functional. The nine Stage 4 tabs price through
// the basis pricing functions (formulas [يحتاج تحققًا] until the Stage 4
// checkpoint), so every new section must carry the honesty label
// «تسعير مبدئي — لسه بيتراجع» and no tab may still say «قريبًا».

var allTabLabels = []string{
	"أوفست",
	"ديجيتال",
	"أوت دور / إن دور + DTF",
	"سلك سكرين",
	"ليزر",
	"كرتون",
	"شغل خارجي",
	"منتجات بيع مباشر",
	"مطبوعات ورقية وخدمات",
	"دفاتر NCR",
	"كتب ونوتات",
}

func TestAllTabsRender(t *testing.T) {
	sqldb := openTestDB(t)
	ts := newWorkOrderServer(t, sqldb)
	cookie := loginSession(t, ts)
	status, body := getWorkOrder(t, ts, cookie)
	if status != http.StatusOK {
		t.Fatalf("GET status = %d, want 200; body: %s", status, body)
	}
	for _, label := range allTabLabels {
		if !strings.Contains(body, label) {
			t.Fatalf("page missing tab label %q", label)
		}
	}
	if strings.Contains(body, "قريبًا") {
		t.Fatalf("page still has a disabled «قريبًا» tab; body: %s", body)
	}
	// One honesty label per new (basis-priced) tab section.
	if got := strings.Count(body, "تسعير مبدئي — لسه بيتراجع"); got < 9 {
		t.Fatalf("unverified-pricing labels = %d, want at least 9 (one per new tab)", got)
	}
	// Every tab posts to the same endpoint with its discriminator.
	for _, tab := range []string{
		"offset", "digital", "outdoor", "silkscreen", "laser", "carton",
		"external", "direct", "services", "ncr", "books",
	} {
		if !strings.Contains(body, `name="tab" value="`+tab+`"`) {
			t.Fatalf("page missing form for tab %q", tab)
		}
	}
}

// basisTabCase is one new tab's happy-path form plus the cost the
// pricing package must produce for those inputs. The stored line total
// must equal pricing.Total(cost, profitPct) — server-side pricing only.
type basisTabCase struct {
	tab       string
	form      url.Values // without csrf_token
	profitPct int
	cost      func(t *testing.T) money.Piaster
}

// mustCost unwraps a pricing call on known-good test inputs.
func mustCost(cost money.Piaster, err error) money.Piaster {
	if err != nil {
		panic(err)
	}
	return cost
}

func basisTabCases() []basisTabCase {
	return []basisTabCase{
		{
			tab: "outdoor",
			form: url.Values{
				"tab": {"outdoor"}, "label": {"بانر محل"}, "qty": {"2"},
				"width_m": {"3"}, "height_m": {"1.5"}, "price_per_sqm": {"120.00"},
				"profit_pct": {"20"},
			},
			profitPct: 20,
			cost: func(t *testing.T) money.Piaster {
				return mustCost(pricing.OutdoorCost(3, 1.5, 12000, 2))
			},
		},
		{
			tab: "silkscreen",
			form: url.Values{
				"tab": {"silkscreen"}, "label": {"تيشيرتات"}, "qty": {"100"},
				"colours": {"3"}, "price_per_colour": {"2.50"},
				"profit_pct": {"20"},
			},
			profitPct: 20,
			cost: func(t *testing.T) money.Piaster {
				return mustCost(pricing.SilkscreenCost(3, 100, 250))
			},
		},
		{
			tab: "laser",
			form: url.Values{
				"tab": {"laser"}, "label": {"حفر أكريليك"}, "qty": {"10"},
				"minutes": {"45"}, "price_per_minute": {"3.00"}, "material": {"أكريليك"},
				"profit_pct": {"20"},
			},
			profitPct: 20,
			cost: func(t *testing.T) money.Piaster {
				return mustCost(pricing.LaserCost(45, 300, "أكريليك"))
			},
		},
		{
			tab: "carton",
			form: url.Values{
				"tab": {"carton"}, "label": {"علب كرتون"}, "qty": {"500"},
				"unit_price": {"4.25"},
				"profit_pct": {"20"},
			},
			profitPct: 20,
			cost: func(t *testing.T) money.Piaster {
				return mustCost(pricing.CartonCost(500, 425))
			},
		},
		{
			tab: "external",
			form: url.Values{
				"tab": {"external"}, "label": {"طباعة عند الغير"}, "qty": {"1"},
				"external_cost": {"1000.00"}, "margin_pct": {"25"},
				"profit_pct": {"0"},
			},
			profitPct: 0,
			cost: func(t *testing.T) money.Piaster {
				return mustCost(pricing.ExternalCost(100000, 25))
			},
		},
		{
			tab: "direct",
			form: url.Values{
				"tab": {"direct"}, "label": {"منتج جاهز"}, "qty": {"50"},
				"tier_min_1": {"1"}, "tier_max_1": {"10"}, "tier_price_1": {"30.00"},
				"tier_min_2": {"11"}, "tier_max_2": {""}, "tier_price_2": {"25.00"},
				"profit_pct": {"20"},
			},
			profitPct: 20,
			cost: func(t *testing.T) money.Piaster {
				return mustCost(pricing.DirectSaleCost(50, []pricing.PriceTier{
					{MinSheets: 1, MaxSheets: 10, PricePerSheet: 3000},
					{MinSheets: 11, MaxSheets: 0, PricePerSheet: 2500},
				}))
			},
		},
		{
			// Paper prints & services: honest services line, qty × unit
			// price validated server-side — no invented formula.
			tab: "services",
			form: url.Values{
				"tab": {"services"}, "label": {"تصوير ورق"}, "qty": {"200"},
				"unit_price": {"1.50"},
				"profit_pct": {"20"},
			},
			profitPct: 20,
			cost: func(t *testing.T) money.Piaster {
				return money.Piaster(200 * 150)
			},
		},
		{
			tab: "ncr",
			form: url.Values{
				"tab": {"ncr"}, "label": {"دفاتر فواتير"}, "qty": {"20"},
				"copies": {"3"}, "colours": {"1"}, "unit_price": {"0.40"},
				"profit_pct": {"20"},
			},
			profitPct: 20,
			cost: func(t *testing.T) money.Piaster {
				return mustCost(pricing.NCRCost(3, 1, 20, 40))
			},
		},
		{
			tab: "books",
			form: url.Values{
				"tab": {"books"}, "label": {"نوتات"}, "qty": {"30"},
				"pages": {"100"}, "binding_price": {"0.10"},
				"profit_pct": {"20"},
			},
			profitPct: 20,
			cost: func(t *testing.T) money.Piaster {
				return mustCost(pricing.BooksCost(100, 30, 10))
			},
		},
	}
}

func TestAllTabsAddPricedLine(t *testing.T) {
	for _, tc := range basisTabCases() {
		t.Run(tc.tab, func(t *testing.T) {
			sqldb := openTestDB(t)
			ts := newWorkOrderServer(t, sqldb)
			cookie := loginSession(t, ts)
			_, body := getWorkOrder(t, ts, cookie)
			form := url.Values{}
			for k, v := range tc.form {
				form[k] = v
			}
			form.Set("csrf_token", extractCSRFToken(t, body))
			form.Set("total", "1") // tampered client total: must be ignored
			resp := postForm(t, ts.URL+"/work-orders/new/lines", form, []*http.Cookie{cookie})
			defer resp.Body.Close()
			respBody, _ := io.ReadAll(resp.Body)
			if resp.StatusCode != http.StatusOK {
				t.Fatalf("POST %s status = %d, want 200; body: %s", tc.tab, resp.StatusCode, respBody)
			}
			cost := tc.cost(t)
			afterProfit, _, _, _, err := pricing.Total(cost, tc.profitPct, 0, 0)
			if err != nil {
				t.Fatal(err)
			}
			var lineTotal, storedQty int64
			var pricingJSON string
			if err := sqldb.QueryRow(
				"SELECT line_total, qty, pricing_json FROM invoice_lines",
			).Scan(&lineTotal, &storedQty, &pricingJSON); err != nil {
				t.Fatal(err)
			}
			if lineTotal != int64(afterProfit) {
				t.Fatalf("%s stored line_total = %d, want %d (pricing function + pipeline)",
					tc.tab, lineTotal, afterProfit)
			}
			if storedQty != 1 {
				t.Fatalf("%s stored qty = %d, want 1 (exact-money storage)", tc.tab, storedQty)
			}
			for _, want := range []string{`"tab":"` + tc.tab + `"`, "basis_pending_verification"} {
				if !strings.Contains(pricingJSON, want) {
					t.Fatalf("%s pricing_json missing %q; got %s", tc.tab, want, pricingJSON)
				}
			}
			if !strings.Contains(string(respBody), afterProfit.String()) {
				t.Fatalf("%s response missing after-profit %s; body: %s", tc.tab, afterProfit, respBody)
			}
		})
	}
}

// One validation rejection per new tab shape: qty 0 → 422 Arabic, draft
// unchanged.
func TestAllTabsRejectZeroQty(t *testing.T) {
	sqldb := openTestDB(t)
	ts := newWorkOrderServer(t, sqldb)
	cookie := loginSession(t, ts)
	_, body := getWorkOrder(t, ts, cookie)
	csrf := extractCSRFToken(t, body)
	for _, tc := range basisTabCases() {
		form := url.Values{}
		for k, v := range tc.form {
			form[k] = v
		}
		form.Set("csrf_token", csrf)
		form.Set("qty", "0")
		resp := postForm(t, ts.URL+"/work-orders/new/lines", form, []*http.Cookie{cookie})
		respBody, _ := io.ReadAll(resp.Body)
		resp.Body.Close()
		if resp.StatusCode != http.StatusUnprocessableEntity {
			t.Fatalf("POST %s qty=0 status = %d, want 422; body: %s", tc.tab, resp.StatusCode, respBody)
		}
		if !strings.Contains(string(respBody), "الكمية") {
			t.Fatalf("POST %s qty=0 body must mention الكمية; body: %s", tc.tab, respBody)
		}
	}
	if n := draftLineCount(t, sqldb); n != 0 {
		t.Fatalf("draft lines = %d, want 0 (draft unchanged)", n)
	}
}

// Tab-specific validation: unknown laser material, uncovered direct-sale
// tier, negative money, and an overflow-scale composition all reject
// with 422 and leave the draft unchanged.
func TestAllTabsRejectBadInputs(t *testing.T) {
	sqldb := openTestDB(t)
	ts := newWorkOrderServer(t, sqldb)
	cookie := loginSession(t, ts)
	_, body := getWorkOrder(t, ts, cookie)
	csrf := extractCSRFToken(t, body)

	base := map[string]url.Values{}
	for _, tc := range basisTabCases() {
		base[tc.tab] = tc.form
	}
	cases := []struct {
		name   string
		tab    string
		mutate func(url.Values)
	}{
		{"laser unknown material", "laser", func(f url.Values) { f.Set("material", "بلاستيك") }},
		{"laser zero minutes", "laser", func(f url.Values) { f.Set("minutes", "0") }},
		{"direct uncovered tier", "direct", func(f url.Values) {
			f.Set("tier_max_2", "40") // qty 50 now covered by no tier
		}},
		{"direct negative tier price", "direct", func(f url.Values) { f.Set("tier_price_1", "-30") }},
		{"carton negative unit price", "carton", func(f url.Values) { f.Set("unit_price", "-4.25") }},
		{"services negative unit price", "services", func(f url.Values) { f.Set("unit_price", "-1") }},
		{"outdoor negative width", "outdoor", func(f url.Values) { f.Set("width_m", "-3") }},
		{"external negative margin", "external", func(f url.Values) { f.Set("margin_pct", "-25") }},
		{"ncr zero copies", "ncr", func(f url.Values) { f.Set("copies", "0") }},
		{"books zero pages", "books", func(f url.Values) { f.Set("pages", "0") }},
		{"silkscreen zero colours", "silkscreen", func(f url.Values) { f.Set("colours", "0") }},
		// Overflow bound (Task 16 pattern): cost far past the cap must
		// reject, never wrap through pricing.Total into a stored line.
		{"carton overflow composition", "carton", func(f url.Values) {
			f.Set("qty", "10000000")
			f.Set("unit_price", "999999999.99")
			f.Set("profit_pct", "1000")
		}},
		{"outdoor overflow composition", "outdoor", func(f url.Values) {
			f.Set("width_m", "10000")
			f.Set("height_m", "10000")
			f.Set("price_per_sqm", "999999999.99")
			f.Set("qty", "10000000")
			f.Set("profit_pct", "1000")
		}},
	}
	for _, tc := range cases {
		form := url.Values{}
		for k, v := range base[tc.tab] {
			form[k] = append([]string(nil), v...)
		}
		form.Set("csrf_token", csrf)
		tc.mutate(form)
		resp := postForm(t, ts.URL+"/work-orders/new/lines", form, []*http.Cookie{cookie})
		respBody, _ := io.ReadAll(resp.Body)
		resp.Body.Close()
		if resp.StatusCode != http.StatusUnprocessableEntity {
			t.Fatalf("%s: status = %d, want 422; body: %s", tc.name, resp.StatusCode, respBody)
		}
	}
	if n := draftLineCount(t, sqldb); n != 0 {
		t.Fatalf("draft lines = %d, want 0 (draft unchanged)", n)
	}
}

// True-cost defect: an external line bought in for 1010.00 with a 20%
// margin sells at 1212.00, but the margin is profit, not cost — the
// draft «التكلفة» column and the stored cost_piasters must stay
// 1010.00, with 1212.00 only as after-profit/line total. A historical
// line whose cost_piasters was already margin-inflated (121200) must
// still display the true cost from external_cost_piasters.
func TestExternalLineShowsTrueCost(t *testing.T) {
	sqldb := openTestDB(t)
	ts := newWorkOrderServer(t, sqldb)
	cookie := loginSession(t, ts)
	_, body := getWorkOrder(t, ts, cookie)
	form := url.Values{
		"tab": {"external"}, "label": {"طباعة عند الغير"}, "qty": {"1"},
		"external_cost": {"1010.00"}, "margin_pct": {"20"}, "profit_pct": {"0"},
		"csrf_token": {extractCSRFToken(t, body)},
	}
	resp := postForm(t, ts.URL+"/work-orders/new/lines", form, []*http.Cookie{cookie})
	respBody, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("POST external status = %d, want 200; body: %s", resp.StatusCode, respBody)
	}
	// Since #277 each editable draft row starts with a delete-action
	// cell (line ID and CSRF token vary), then the data cells. The
	// pattern pins the whole row: delete form for a numeric line ID
	// immediately followed by label, qty, true cost 1010.00 and
	// after-profit 1212.00 as contiguous cells ending the row.
	wantRow := regexp.MustCompile(
		`<tr><td><form method="post" action="/work-orders/new/lines/[0-9]+/delete">(?s:.*?)</form></td>` +
			`<td>طباعة عند الغير</td><td>1</td><td>1010\.00</td><td>1212\.00</td></tr>`)
	if !wantRow.Match(respBody) {
		t.Fatalf("draft line row missing %q; body: %s", wantRow, respBody)
	}
	var lineTotal int64
	var pricingJSON string
	if err := sqldb.QueryRow(
		"SELECT line_total, pricing_json FROM invoice_lines",
	).Scan(&lineTotal, &pricingJSON); err != nil {
		t.Fatal(err)
	}
	if lineTotal != 121200 {
		t.Fatalf("stored line_total = %d, want 121200 (1010 + 20%% margin)", lineTotal)
	}
	for _, want := range []string{
		`"cost_piasters":101000`, `"external_cost_piasters":101000`,
		`"after_profit_piasters":121200`,
	} {
		if !strings.Contains(pricingJSON, want) {
			t.Fatalf("pricing_json missing %q; got %s", want, pricingJSON)
		}
	}

	// Historical record: cost_piasters already margin-inflated by the
	// old write path. The draft must still show the true bought-in
	// cost, derived from external_cost_piasters — no backfill needed.
	if _, err := sqldb.Exec(
		`UPDATE invoice_lines SET pricing_json =
		 '{"tab":"external","qty":1,"external_cost_piasters":101000,"margin_pct":20,"profit_pct":0,"cost_piasters":121200,"after_profit_piasters":121200}'`,
	); err != nil {
		t.Fatal(err)
	}
	status, body := getWorkOrder(t, ts, cookie)
	if status != http.StatusOK {
		t.Fatalf("GET status = %d, want 200; body: %s", status, body)
	}
	if !wantRow.MatchString(body) {
		t.Fatalf("historical draft line row missing %q; body: %s", wantRow, body)
	}
}
