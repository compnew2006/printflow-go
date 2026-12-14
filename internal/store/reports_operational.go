package store

import (
	"context"
	"fmt"
	"sort"
	"time"

	"printflow-go/internal/money"
)

// Operational reports (reports index): the missing day-to-day
// reports beside MonthlySummary (reports.go) and VATReport
// (tax_report.go), each computed from existing rows only — no new
// tables, no journal/chart of accounts (full accounting stays
// deferred by owner decision). Every report is one uniform table
// set so the page and its CSV are the same computation rendered
// twice, never two divergent ones.
//
// Dedupe against reports.go: TopServices there is the summary's
// top-5 slice; top-products here is the full ranked list with
// quantities. Collections/wallets/employees/job profitability stay
// only in the summary. Aging reuses AgingBuckets (payments.go, also
// shown on follow-ups) instead of a second bucket computation, and
// customer balances reuse customerReconciledExpr (customers.go) so
// the report, the customers list and TotalCustomerDebt agree.
//
// Branch scope follows MonthlySummary: branch-scoped unless
// branches.cross. Tenant-shared records (customers, suppliers)
// carry their full opening balance in every scope — it has no
// branch attribution — so branch totals of those two reports must
// never be summed across branches (the notes say so on the page).
// Money is base currency; foreign-currency invoice lines convert
// per line at the invoice snapshot rate, like summarySales.

// ReportTable is one uniform report table: preformatted cells
// (money via money.Piaster.String, counts as plain integers).
// Numeric marks the columns whose cells are numbers, so the CSV
// writer formula-neutralises text cells only and a negative amount
// stays numeric. Total, when present, is the footer row.
type ReportTable struct {
	Title   string
	Headers []string
	Numeric []bool
	Rows    [][]string
	Total   []string
	Empty   string // shown when Rows is empty
}

// OperationalReport is one slug's tables plus honesty notes.
type OperationalReport struct {
	Tables []ReportTable
	Notes  []string
}

// OperationalReportSlugs lists the period-based and snapshot slugs
// OperationalReport serves. The handler's index groups them; this
// list is the store's half of the contract.
var operationalPeriodSlugs = map[string]bool{
	"top-products":      true,
	"pos-summary":       true,
	"expenses-summary":  true,
	"sales-by-day":      true,
	"sales-by-user":     true,
	"payments-summary":  true,
	"purchases-summary": true,
}

// IsOperationalPeriodReport reports whether slug needs a from/to
// period (the rest are as-of-now snapshots).
func IsOperationalPeriodReport(slug string) bool {
	return operationalPeriodSlugs[slug]
}

// OperationalReport computes the report for slug under scope sc.
// Period slugs validate from/to like MonthlySummary; snapshot
// slugs ignore them and read as of now. found=false (nil error)
// for an unknown slug.
func (s *Store) OperationalReport(ctx context.Context, sc BranchScope, slug, from, to string, now time.Time) (OperationalReport, bool, error) {
	if operationalPeriodSlugs[slug] {
		if _, _, err := parseReportPeriod(from, to); err != nil {
			return OperationalReport{}, true, err
		}
	}
	var (
		rep OperationalReport
		err error
	)
	switch slug {
	case "top-products":
		rep, err = s.reportTopProducts(ctx, sc, from, to)
	case "pos-summary":
		rep, err = s.reportPOSSummary(ctx, sc, from, to)
	case "expenses-summary":
		rep, err = s.reportExpensesSummary(ctx, sc, from, to)
	case "sales-by-day":
		rep, err = s.reportSalesByDay(ctx, sc, from, to)
	case "sales-by-user":
		rep, err = s.reportSalesByUser(ctx, sc, from, to)
	case "payments-summary":
		rep, err = s.reportPaymentsSummary(ctx, sc, from, to)
	case "purchases-summary":
		rep, err = s.reportPurchasesSummary(ctx, sc, from, to)
	case "customer-balances":
		rep, err = s.reportCustomerBalances(ctx, sc, now)
	case "supplier-balances":
		rep, err = s.reportSupplierBalances(ctx, sc)
	case "low-stock":
		rep, err = s.reportLowStock(ctx, sc)
	case "stage-counts":
		rep, err = s.reportStageCounts(ctx, sc, now)
	default:
		return OperationalReport{}, false, nil
	}
	if err != nil {
		return OperationalReport{}, true, err
	}
	return rep, true, nil
}

// reportTopProducts ranks every finalised invoice-line label in the
// period by gross amount (qty x unit_price, before discount/VAT —
// the discount is per-invoice and never allocated to lines, same
// rule as TopService), converted to base currency per line.
func (s *Store) reportTopProducts(ctx context.Context, sc BranchScope, from, to string) (OperationalReport, error) {
	scopeClause := ""
	var scopeArgs []any
	if clause, cargs := BranchScopeClause(sc); clause != "" {
		scopeClause = " AND i." + clause
		scopeArgs = cargs
	}
	rows, err := s.db.QueryContext(ctx,
		`SELECT l.label, l.qty, l.unit_price, i.exchange_rate_micro
		 FROM invoice_lines l JOIN invoices i ON i.id = l.invoice_id
		 WHERE i.status = ? AND date(i.created_at, 'localtime') BETWEEN ? AND ?`+scopeClause,
		append([]any{InvoiceStatusFinalised, from, to}, scopeArgs...)...)
	if err != nil {
		return OperationalReport{}, fmt.Errorf("report top products: %w", err)
	}
	defer rows.Close()
	type agg struct {
		qty, lines int64
		amount     money.Piaster
	}
	byLabel := map[string]*agg{}
	for rows.Next() {
		var label string
		var qty int
		var unitPrice, rateMicro int64
		if err := rows.Scan(&label, &qty, &unitPrice, &rateMicro); err != nil {
			return OperationalReport{}, fmt.Errorf("scan report top product: %w", err)
		}
		a := byLabel[label]
		if a == nil {
			a = &agg{}
			byLabel[label] = a
		}
		a.qty += int64(qty)
		a.lines++
		a.amount += money.ConvertMinor(money.Piaster(int64(qty)*unitPrice), rateMicro)
	}
	if err := rows.Err(); err != nil {
		return OperationalReport{}, fmt.Errorf("report top products: %w", err)
	}
	labels := make([]string, 0, len(byLabel))
	for label := range byLabel {
		labels = append(labels, label)
	}
	sort.Slice(labels, func(i, j int) bool {
		if byLabel[labels[i]].amount != byLabel[labels[j]].amount {
			return byLabel[labels[i]].amount > byLabel[labels[j]].amount
		}
		return labels[i] < labels[j]
	})
	table := ReportTable{
		Title:   "أعلى المنتجات والخدمات",
		Headers: []string{"المنتج/الخدمة", "الكمية", "عدد البنود", "المبيعات قبل الخصم والضريبة"},
		Numeric: []bool{false, true, true, true},
		Empty:   "مفيش بنود فواتير مقفولة في الفترة دي",
	}
	var totalQty, totalLines int64
	var totalAmount money.Piaster
	for _, label := range labels {
		a := byLabel[label]
		table.Rows = append(table.Rows, []string{
			label, fmt.Sprint(a.qty), fmt.Sprint(a.lines), a.amount.String(),
		})
		totalQty += a.qty
		totalLines += a.lines
		totalAmount += a.amount
	}
	table.Total = []string{"الإجمالي", fmt.Sprint(totalQty), fmt.Sprint(totalLines), totalAmount.String()}
	return OperationalReport{
		Tables: []ReportTable{table},
		Notes: []string{
			"المبلغ إجمالي البند (الكمية × سعر الوحدة) قبل خصم الفاتورة والضريبة — الخصم على الفاتورة كلها ومش بيتوزع على البنود. الملخص العام بيعرض أعلى 5 بس، والتقرير ده القائمة كاملة مرتبة بالمبلغ.",
		},
	}, nil
}

// reportPOSSummary totals POS sales and refunds in the period by
// payment kind. The POS page reconciles one shift at a time; this
// is the period view. Amounts are what the customer paid/refunded
// (pos_sales.amount, VAT and fee included as charged); the fee
// column is the recorded method fee.
func (s *Store) reportPOSSummary(ctx context.Context, sc BranchScope, from, to string) (OperationalReport, error) {
	query := `SELECT kind, method_kind, COUNT(*), COALESCE(SUM(amount), 0), COALESCE(SUM(fee_amount), 0)
		FROM pos_sales
		WHERE date(created_at, 'localtime') BETWEEN ? AND ?`
	args := []any{from, to}
	if clause, cargs := BranchScopeClause(sc); clause != "" {
		query += " AND " + clause
		args = append(args, cargs...)
	}
	query += ` GROUP BY kind, method_kind
		ORDER BY CASE kind WHEN 'sale' THEN 0 ELSE 1 END,
		         CASE method_kind WHEN 'cash' THEN 0 WHEN 'card' THEN 1 ELSE 2 END`
	rows, err := s.db.QueryContext(ctx, query, args...)
	if err != nil {
		return OperationalReport{}, fmt.Errorf("report pos summary: %w", err)
	}
	defer rows.Close()
	table := ReportTable{
		Title:   "ملخص نقطة البيع",
		Headers: []string{"النوع", "طريقة الدفع", "عدد العمليات", "المبلغ", "رسوم الدفع"},
		Numeric: []bool{false, false, true, true, true},
		Empty:   "مفيش عمليات نقطة بيع في الفترة دي",
	}
	var netAmount, netFee money.Piaster
	for rows.Next() {
		var kind, method string
		var count int
		var amount, fee int64
		if err := rows.Scan(&kind, &method, &count, &amount, &fee); err != nil {
			return OperationalReport{}, fmt.Errorf("scan report pos summary: %w", err)
		}
		kindLabel := "بيع"
		if kind == "refund" {
			kindLabel = "استرداد"
			netAmount -= money.Piaster(amount)
			netFee -= money.Piaster(fee)
		} else {
			netAmount += money.Piaster(amount)
			netFee += money.Piaster(fee)
		}
		table.Rows = append(table.Rows, []string{
			kindLabel, POSMethodKindLabel(method), fmt.Sprint(count),
			money.Piaster(amount).String(), money.Piaster(fee).String(),
		})
	}
	if err := rows.Err(); err != nil {
		return OperationalReport{}, fmt.Errorf("report pos summary: %w", err)
	}
	table.Total = []string{"الصافي (بيع − استرداد)", "", "", netAmount.String(), netFee.String()}
	return OperationalReport{
		Tables: []ReportTable{table},
		Notes: []string{
			"المبلغ هو اللي العميل دفعه أو استرده فعلًا من الكاشير (شامل الضريبة ورسوم الدفع زي ما اتحسبت وقت البيع). مبيعات الكاشير داخلة أصلًا في فواتير الملخص العام — التقرير ده بيقسمها بطريقة الدفع بس، فما تجمعش الاتنين.",
		},
	}, nil
}

// reportExpensesSummary groups period expenses by label, with the
// recorded input VAT beside each label. Branch attribution is the
// effective branch COALESCE(wallet branch, expenses.branch_id),
// exactly like summaryExpenses: a tenant-level expense (no wallet,
// no branch) joins only the cross-branch scope.
func (s *Store) reportExpensesSummary(ctx context.Context, sc BranchScope, from, to string) (OperationalReport, error) {
	query := `SELECT e.label, COUNT(*), COALESCE(SUM(e.amount), 0), COALESCE(SUM(e.vat_amount), 0)
		FROM expenses e LEFT JOIN wallets w ON w.id = e.wallet_id
		WHERE date(e.spent_at, 'localtime') BETWEEN ? AND ?`
	args := []any{from, to}
	if !sc.CrossBranch {
		query += " AND COALESCE(w.branch_id, e.branch_id) = ?"
		args = append(args, sc.BranchID)
	}
	query += " GROUP BY e.label ORDER BY SUM(e.amount) DESC, e.label"
	rows, err := s.db.QueryContext(ctx, query, args...)
	if err != nil {
		return OperationalReport{}, fmt.Errorf("report expenses summary: %w", err)
	}
	defer rows.Close()
	table := ReportTable{
		Title:   "المصروفات حسب البند",
		Headers: []string{"البند", "عدد المصروفات", "المبلغ", "ضريبة مدخلات مسجلة"},
		Numeric: []bool{false, true, true, true},
		Empty:   "مفيش مصروفات في الفترة دي",
	}
	var totalCount int
	var totalAmount, totalVAT money.Piaster
	for rows.Next() {
		var label string
		var count int
		var amount, vat int64
		if err := rows.Scan(&label, &count, &amount, &vat); err != nil {
			return OperationalReport{}, fmt.Errorf("scan report expenses summary: %w", err)
		}
		table.Rows = append(table.Rows, []string{
			label, fmt.Sprint(count), money.Piaster(amount).String(), money.Piaster(vat).String(),
		})
		totalCount += count
		totalAmount += money.Piaster(amount)
		totalVAT += money.Piaster(vat)
	}
	if err := rows.Err(); err != nil {
		return OperationalReport{}, fmt.Errorf("report expenses summary: %w", err)
	}
	table.Total = []string{"الإجمالي", fmt.Sprint(totalCount), totalAmount.String(), totalVAT.String()}
	notes := []string{
		"ضريبة المدخلات هي اللي اتسجلت مع المصروف من فاتورة المورد، مش محسوبة بنسبة من المبلغ.",
	}
	if !sc.CrossBranch {
		notes = append(notes, "المصروف اللي من غير محفظة ومن غير فرع بيظهر في نطاق كل الفروع بس، زي الملخص العام بالظبط.")
	}
	return OperationalReport{Tables: []ReportTable{table}, Notes: notes}, nil
}

// reportCustomerBalances lists every customer with a non-zero
// reconciled balance (opening + finalised grands in scope −
// payments in scope, customerReconciledExpr) plus the aging
// buckets of unpaid invoice balances (AgingBuckets). The two
// totals honestly differ: balances include the opening balance,
// aging counts invoice remainders only.
func (s *Store) reportCustomerBalances(ctx context.Context, sc BranchScope, now time.Time) (OperationalReport, error) {
	reconciled, args := customerReconciledExpr(sc)
	rows, err := s.db.QueryContext(ctx,
		`SELECT c.name, c.phone, `+reconciled+` AS balance
		 FROM customers c
		 WHERE (`+reconciled+`) != 0
		 ORDER BY balance DESC, c.name`,
		append(args, args...)...)
	if err != nil {
		return OperationalReport{}, fmt.Errorf("report customer balances: %w", err)
	}
	defer rows.Close()
	table := ReportTable{
		Title:   "أرصدة العملاء",
		Headers: []string{"العميل", "الهاتف", "الرصيد"},
		Numeric: []bool{false, false, true},
		Empty:   "مفيش عملاء عليهم أو ليهم رصيد",
	}
	var totalOwed money.Piaster
	for rows.Next() {
		var name, phone string
		var balance int64
		if err := rows.Scan(&name, &phone, &balance); err != nil {
			return OperationalReport{}, fmt.Errorf("scan report customer balance: %w", err)
		}
		table.Rows = append(table.Rows, []string{name, phone, money.Piaster(balance).String()})
		if balance > 0 {
			totalOwed += money.Piaster(balance)
		}
	}
	if err := rows.Err(); err != nil {
		return OperationalReport{}, fmt.Errorf("report customer balances: %w", err)
	}
	table.Total = []string{"إجمالي المستحق على العملاء", "", totalOwed.String()}

	current, d30, d60, d90plus, err := s.AgingBuckets(ctx, sc, now)
	if err != nil {
		return OperationalReport{}, err
	}
	aging := ReportTable{
		Title:   "تقادم مستحقات الفواتير",
		Headers: []string{"عمر الفاتورة من تاريخ إقفالها", "المبلغ المتبقي"},
		Numeric: []bool{false, true},
		Empty:   "مفيش فواتير عليها باقي",
		Rows: [][]string{
			{"لحد 30 يوم", current.String()},
			{"31 لحد 60 يوم", d30.String()},
			{"61 لحد 90 يوم", d60.String()},
			{"أكتر من 90 يوم", d90plus.String()},
		},
		Total: []string{"الإجمالي", (current + d30 + d60 + d90plus).String()},
	}
	return OperationalReport{
		Tables: []ReportTable{table, aging},
		Notes: []string{
			"الرصيد الموجب على العميل والسالب له (دفعة مقدمة أو زيادة). إجمالي المستحق بيجمع الموجب بس — رصيد عميل له ما بيخصمش من اللي على غيره.",
			"تقادم المستحقات على بواقي الفواتير المقفولة بس ومن تاريخ إقفالها (مفيش تاريخ استحقاق مسجل)، فإجماليه بيختلف عن أرصدة العملاء اللي شاملة الرصيد الافتتاحي.",
			"الرصيد الافتتاحي للعميل على مستوى المطبعة كلها وبيظهر كامل في أي نطاق فرع — ما تجمعش إجمالي فروع على بعضه.",
		},
	}, nil
}

// reportSupplierBalances lists suppliers with a non-zero recorded
// balance or an open purchase order, with the value still to be
// received on open POs in scope. The supplier balance is the
// recorded (opening/manual) figure — purchase orders and expenses
// do not move it, and the note says so instead of implying a
// payable ledger that does not exist.
func (s *Store) reportSupplierBalances(ctx context.Context, sc BranchScope) (OperationalReport, error) {
	poScope := ""
	var poArgs []any
	if !sc.CrossBranch {
		poScope = " AND po.branch_id = ?"
		poArgs = []any{sc.BranchID}
	}
	rows, err := s.db.QueryContext(ctx,
		`SELECT sup.name, sup.phone, sup.balance,
			(SELECT COUNT(*) FROM purchase_orders po
			 WHERE po.supplier_id = sup.id AND po.status != 'received'`+poScope+`),
			COALESCE((SELECT SUM((l.qty_ordered - l.qty_received) * l.unit_price)
			 FROM purchase_order_lines l
			 JOIN purchase_orders po ON po.id = l.po_id
			 WHERE po.supplier_id = sup.id AND po.status != 'received'`+poScope+`), 0)
		 FROM suppliers sup
		 ORDER BY sup.balance DESC, sup.name`,
		append(poArgs, poArgs...)...)
	if err != nil {
		return OperationalReport{}, fmt.Errorf("report supplier balances: %w", err)
	}
	defer rows.Close()
	table := ReportTable{
		Title:   "أرصدة الموردين",
		Headers: []string{"المورد", "الهاتف", "الرصيد المستحق له", "أوامر شراء مفتوحة", "قيمة لسه ما استلمتش", "ملحوظة"},
		Numeric: []bool{false, false, true, true, true, false},
		Empty:   "مفيش موردين عليهم رصيد أو أوامر شراء مفتوحة",
	}
	var totalOwed, totalOpen money.Piaster
	for rows.Next() {
		var name, phone string
		var balance, openValue int64
		var openCount int
		if err := rows.Scan(&name, &phone, &balance, &openCount, &openValue); err != nil {
			return OperationalReport{}, fmt.Errorf("scan report supplier balance: %w", err)
		}
		if balance == 0 && openCount == 0 {
			continue
		}
		note := ""
		if balance < 0 {
			note = "رصيد مقدم لصالحنا"
		}
		table.Rows = append(table.Rows, []string{
			name, phone, money.Piaster(balance).String(), fmt.Sprint(openCount),
			money.Piaster(openValue).String(), note,
		})
		if balance > 0 {
			totalOwed += money.Piaster(balance)
		}
		totalOpen += money.Piaster(openValue)
	}
	if err := rows.Err(); err != nil {
		return OperationalReport{}, fmt.Errorf("report supplier balances: %w", err)
	}
	table.Total = []string{"الإجمالي", "", totalOwed.String(), "", totalOpen.String(), ""}
	return OperationalReport{
		Tables: []ReportTable{table},
		Notes: []string{
			"رصيد المورد هو المسجل عليه (افتتاحي أو يدوي) ومش بيتحرك بأوامر الشراء ولا المصروفات — مفيش دفتر مدفوعات موردين، فالرقم ده مش مستحق محاسبي مؤكد.",
			"قيمة لسه ما استلمتش = (الكمية المطلوبة − المستلمة) × سعر أمر الشراء للأوامر اللي لسه ما اكتملش استلامها في النطاق ده. إجمالي المستحق بيجمع الأرصدة الموجبة بس.",
		},
	}, nil
}

// reportLowStock lists paper stock per branch, lowest first. There
// is no reorder threshold in the schema, so the report shows the
// actual quantities (zero = نفد) instead of inventing a low level.
// A paper with no branch_stock row in a branch is honestly zero
// there (papers x branches LEFT JOIN), not invisible.
func (s *Store) reportLowStock(ctx context.Context, sc BranchScope) (OperationalReport, error) {
	query := `SELECT p.kind, p.gsm, p.width_mm, p.height_mm, b.name,
			COALESCE(bs.qty, 0), p.price_per_sheet
		FROM papers p
		CROSS JOIN branches b
		LEFT JOIN branch_stock bs ON bs.paper_id = p.id AND bs.branch_id = b.id`
	var args []any
	if !sc.CrossBranch {
		query += " WHERE b.id = ?"
		args = append(args, sc.BranchID)
	}
	query += " ORDER BY COALESCE(bs.qty, 0) ASC, p.kind, p.gsm, b.id LIMIT 200"
	rows, err := s.db.QueryContext(ctx, query, args...)
	if err != nil {
		return OperationalReport{}, fmt.Errorf("report low stock: %w", err)
	}
	defer rows.Close()
	table := ReportTable{
		Title:   "أقل مخزون ورق",
		Headers: []string{"الورق", "الفرع", "الأفرخ", "سعر الفرخ", "قيمة المخزون", "الحالة"},
		Numeric: []bool{false, false, true, true, true, false},
		Empty:   "مفيش ورق في الكتالوج",
	}
	for rows.Next() {
		var kind, branch string
		var gsm, width, height, qty int
		var price int64
		if err := rows.Scan(&kind, &gsm, &width, &height, &branch, &qty, &price); err != nil {
			return OperationalReport{}, fmt.Errorf("scan report low stock: %w", err)
		}
		status := "موجود"
		if qty == 0 {
			status = "نفد"
		}
		table.Rows = append(table.Rows, []string{
			fmt.Sprintf("%s %d جرام %d×%d مم", kind, gsm, width, height),
			branch, fmt.Sprint(qty), money.Piaster(price).String(),
			money.Piaster(int64(qty) * price).String(), status,
		})
	}
	if err := rows.Err(); err != nil {
		return OperationalReport{}, fmt.Errorf("report low stock: %w", err)
	}
	return OperationalReport{
		Tables: []ReportTable{table},
		Notes: []string{
			"مرتب من الأقل للأعلى. مفيش حد إعادة طلب مسجل في النظام، فالتقرير بيعرض الكمية الفعلية بس (صفر = نفد) من غير ما يخترع حد تنبيه. قيمة المخزون بسعر الفرخ الحالي في الكتالوج. بيعرض أقل 200 سطر.",
		},
	}, nil
}

// reportStageCounts counts work orders per production stage in
// scope, with the overdue count beside each stage using the
// tracking predicate (due_date < today and not delivered —
// listOrders' lateOnly rule).
func (s *Store) reportStageCounts(ctx context.Context, sc BranchScope, now time.Time) (OperationalReport, error) {
	today := now.Format(reportDateLayout)
	joinScope := ""
	var args []any
	if clause, cargs := BranchScopeClause(sc); clause != "" {
		joinScope = " AND o." + clause
		args = append(args, cargs...)
	}
	rows, err := s.db.QueryContext(ctx,
		`SELECT st.name, COUNT(o.id),
			COALESCE(SUM(CASE WHEN o.due_date IS NOT NULL AND o.due_date < ?
				AND o.stage_id != ? THEN 1 ELSE 0 END), 0)
		 FROM stages st
		 LEFT JOIN orders o ON o.stage_id = st.id`+joinScope+`
		 GROUP BY st.id, st.name, st.position
		 ORDER BY st.position`,
		append([]any{today, deliveredStageID()}, args...)...)
	if err != nil {
		return OperationalReport{}, fmt.Errorf("report stage counts: %w", err)
	}
	defer rows.Close()
	table := ReportTable{
		Title:   "أوامر الشغل حسب المرحلة",
		Headers: []string{"المرحلة", "أوامر الشغل", "متأخرة"},
		Numeric: []bool{false, true, true},
		Empty:   "مفيش مراحل إنتاج",
	}
	var totalOrders, totalOverdue int
	for rows.Next() {
		var name string
		var count, overdue int
		if err := rows.Scan(&name, &count, &overdue); err != nil {
			return OperationalReport{}, fmt.Errorf("scan report stage count: %w", err)
		}
		table.Rows = append(table.Rows, []string{name, fmt.Sprint(count), fmt.Sprint(overdue)})
		totalOrders += count
		totalOverdue += overdue
	}
	if err := rows.Err(); err != nil {
		return OperationalReport{}, fmt.Errorf("report stage counts: %w", err)
	}
	table.Total = []string{"الإجمالي", fmt.Sprint(totalOrders), fmt.Sprint(totalOverdue)}
	return OperationalReport{
		Tables: []ReportTable{table},
		Notes: []string{
			"المتأخرة = تاريخ التسليم عدى والشغلانة لسه ما اتسلمتش، زي قائمة متابعة الإنتاج بالظبط. الشغلانة من غير تاريخ تسليم ما بتتحسبش متأخرة.",
		},
	}, nil
}

// periodInvoice is one finalised invoice in a period with its
// recomputed base-currency grand total and payments against it —
// the shared input of the sales-by-day / sales-by-user reports, so
// both agree with MonthlySummary's per-invoice maths
// (TotalsWithFeeVAT + snapshot-rate conversion).
type periodInvoice struct {
	day       string
	createdBy string
	grand     money.Piaster
	paid      money.Piaster
}

func (s *Store) periodInvoices(ctx context.Context, sc BranchScope, from, to string) ([]periodInvoice, error) {
	scopeClause := ""
	var scopeArgs []any
	if clause, cargs := BranchScopeClause(sc); clause != "" {
		scopeClause = " AND i." + clause
		scopeArgs = cargs
	}
	rows, err := s.db.QueryContext(ctx,
		`SELECT date(i.created_at, 'localtime'), COALESCE(u.name, ''),
			i.discount_pct, i.fee_amount, i.vat_bps, i.exchange_rate_micro,
			COALESCE((SELECT SUM(qty * unit_price) FROM invoice_lines
			          WHERE invoice_id = i.id), 0),
			COALESCE((SELECT SUM(amount) FROM payments
			          WHERE invoice_id = i.id), 0)
		 FROM invoices i LEFT JOIN users u ON u.id = i.created_by
		 WHERE i.status = ? AND date(i.created_at, 'localtime') BETWEEN ? AND ?`+scopeClause,
		append([]any{InvoiceStatusFinalised, from, to}, scopeArgs...)...)
	if err != nil {
		return nil, fmt.Errorf("report period invoices: %w", err)
	}
	defer rows.Close()
	var invoices []periodInvoice
	for rows.Next() {
		var inv periodInvoice
		var discountPct, vatBps int
		var fee, rateMicro, subtotal, paid int64
		if err := rows.Scan(&inv.day, &inv.createdBy, &discountPct, &fee, &vatBps,
			&rateMicro, &subtotal, &paid); err != nil {
			return nil, fmt.Errorf("scan report period invoice: %w", err)
		}
		totals := TotalsWithFeeVAT(money.Piaster(subtotal), discountPct, money.Piaster(fee), vatBps)
		inv.grand = money.ConvertMinor(totals.Grand, rateMicro)
		inv.paid = money.Piaster(paid)
		invoices = append(invoices, inv)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("report period invoices: %w", err)
	}
	return invoices, nil
}

// reportSalesByDay is the daily sales rhythm of the period:
// finalised invoice count and grand total per server-local day.
func (s *Store) reportSalesByDay(ctx context.Context, sc BranchScope, from, to string) (OperationalReport, error) {
	invoices, err := s.periodInvoices(ctx, sc, from, to)
	if err != nil {
		return OperationalReport{}, err
	}
	type agg struct {
		count int
		grand money.Piaster
	}
	byDay := map[string]*agg{}
	for _, inv := range invoices {
		a := byDay[inv.day]
		if a == nil {
			a = &agg{}
			byDay[inv.day] = a
		}
		a.count++
		a.grand += inv.grand
	}
	days := make([]string, 0, len(byDay))
	for day := range byDay {
		days = append(days, day)
	}
	sort.Strings(days)
	table := ReportTable{
		Title:   "المبيعات باليوم",
		Headers: []string{"اليوم", "فواتير مقفولة", "إجمالي المبيعات"},
		Numeric: []bool{false, true, true},
		Empty:   "مفيش فواتير مقفولة في الفترة دي",
	}
	var totalCount int
	var totalGrand money.Piaster
	for _, day := range days {
		a := byDay[day]
		table.Rows = append(table.Rows, []string{day, fmt.Sprint(a.count), a.grand.String()})
		totalCount += a.count
		totalGrand += a.grand
	}
	table.Total = []string{"الإجمالي", fmt.Sprint(totalCount), totalGrand.String()}
	return OperationalReport{
		Tables: []ReportTable{table},
		Notes: []string{
			"إجمالي المبيعات شامل الضريبة ورسوم الدفع المسجلة، ومحسوب من بنود كل فاتورة مقفولة زي الملخص العام. اليوم بتوقيت السيرفر المحلي.",
		},
	}, nil
}

// reportSalesByUser attributes period sales to the user who
// created each finalised invoice (invoices.created_by), with what
// was paid against those invoices and what remains. Distinct from
// the summary's assignee order counts (production assignment).
func (s *Store) reportSalesByUser(ctx context.Context, sc BranchScope, from, to string) (OperationalReport, error) {
	invoices, err := s.periodInvoices(ctx, sc, from, to)
	if err != nil {
		return OperationalReport{}, err
	}
	type agg struct {
		count       int
		grand, paid money.Piaster
	}
	byUser := map[string]*agg{}
	for _, inv := range invoices {
		name := inv.createdBy
		if name == "" {
			name = "مستخدم غير معروف"
		}
		a := byUser[name]
		if a == nil {
			a = &agg{}
			byUser[name] = a
		}
		a.count++
		a.grand += inv.grand
		a.paid += inv.paid
	}
	names := make([]string, 0, len(byUser))
	for name := range byUser {
		names = append(names, name)
	}
	sort.Slice(names, func(i, j int) bool {
		if byUser[names[i]].grand != byUser[names[j]].grand {
			return byUser[names[i]].grand > byUser[names[j]].grand
		}
		return names[i] < names[j]
	})
	table := ReportTable{
		Title:   "مبيعات المستخدمين",
		Headers: []string{"المستخدم", "فواتير مقفولة", "إجمالي المبيعات", "المدفوع منها", "المتبقي"},
		Numeric: []bool{false, true, true, true, true},
		Empty:   "مفيش فواتير مقفولة في الفترة دي",
	}
	var totalCount int
	var totalGrand, totalPaid money.Piaster
	for _, name := range names {
		a := byUser[name]
		table.Rows = append(table.Rows, []string{
			name, fmt.Sprint(a.count), a.grand.String(), a.paid.String(),
			(a.grand - a.paid).String(),
		})
		totalCount += a.count
		totalGrand += a.grand
		totalPaid += a.paid
	}
	table.Total = []string{"الإجمالي", fmt.Sprint(totalCount), totalGrand.String(),
		totalPaid.String(), (totalGrand - totalPaid).String()}
	return OperationalReport{
		Tables: []ReportTable{table},
		Notes: []string{
			"الفاتورة بتتنسب للمستخدم اللي أنشأها، والمدفوع هو كل الدفعات المسجلة عليها لحد دلوقتي حتى لو اتدفعت بعد الفترة. ده غير عدد أوامر الشغل المسندة في الملخص العام.",
		},
	}, nil
}

// reportPaymentsSummary totals customer payments received in the
// period by method (payments.paid_at, branch scope on the payment
// row). POS takings record payments too, so this includes cashier
// money — the note keeps it from being added to POS summary.
func (s *Store) reportPaymentsSummary(ctx context.Context, sc BranchScope, from, to string) (OperationalReport, error) {
	query := `SELECT method, COUNT(*), COALESCE(SUM(amount), 0)
		FROM payments
		WHERE date(paid_at, 'localtime') BETWEEN ? AND ?`
	args := []any{from, to}
	if clause, cargs := BranchScopeClause(sc); clause != "" {
		query += " AND " + clause
		args = append(args, cargs...)
	}
	query += " GROUP BY method ORDER BY SUM(amount) DESC, method"
	rows, err := s.db.QueryContext(ctx, query, args...)
	if err != nil {
		return OperationalReport{}, fmt.Errorf("report payments summary: %w", err)
	}
	defer rows.Close()
	table := ReportTable{
		Title:   "المدفوعات المستلمة حسب الطريقة",
		Headers: []string{"طريقة الدفع", "عدد الدفعات", "المبلغ"},
		Numeric: []bool{false, true, true},
		Empty:   "مفيش دفعات مستلمة في الفترة دي",
	}
	var totalCount int
	var totalAmount money.Piaster
	for rows.Next() {
		var method string
		var count int
		var amount int64
		if err := rows.Scan(&method, &count, &amount); err != nil {
			return OperationalReport{}, fmt.Errorf("scan report payments summary: %w", err)
		}
		table.Rows = append(table.Rows, []string{
			PaymentMethodLabel(method), fmt.Sprint(count), money.Piaster(amount).String(),
		})
		totalCount += count
		totalAmount += money.Piaster(amount)
	}
	if err := rows.Err(); err != nil {
		return OperationalReport{}, fmt.Errorf("report payments summary: %w", err)
	}
	table.Total = []string{"الإجمالي", fmt.Sprint(totalCount), totalAmount.String()}
	return OperationalReport{
		Tables: []ReportTable{table},
		Notes: []string{
			"كل دفعة عميل اتسجلت في الفترة بطريقتها، شاملة دفعات الكاشير — فما تجمعش الإجمالي ده مع ملخص نقطة البيع. استردادات الكاشير مش دفعات ومش داخلة هنا.",
		},
	}, nil
}

// reportPurchasesSummary totals purchase orders created in the
// period per supplier: ordered value, received value and the
// unreceived remainder. There is no supplier-payment ledger, so
// the remainder is unreceived goods value, never a payable.
func (s *Store) reportPurchasesSummary(ctx context.Context, sc BranchScope, from, to string) (OperationalReport, error) {
	query := `SELECT sup.name, COUNT(DISTINCT po.id),
			COALESCE(SUM(l.qty_ordered * l.unit_price), 0),
			COALESCE(SUM(l.qty_received * l.unit_price), 0)
		FROM purchase_orders po
		JOIN suppliers sup ON sup.id = po.supplier_id
		LEFT JOIN purchase_order_lines l ON l.po_id = po.id
		WHERE date(po.created_at, 'localtime') BETWEEN ? AND ?`
	args := []any{from, to}
	if clause, cargs := BranchScopeClause(sc); clause != "" {
		query += " AND po." + clause
		args = append(args, cargs...)
	}
	query += " GROUP BY sup.id, sup.name ORDER BY 3 DESC, sup.name"
	rows, err := s.db.QueryContext(ctx, query, args...)
	if err != nil {
		return OperationalReport{}, fmt.Errorf("report purchases summary: %w", err)
	}
	defer rows.Close()
	table := ReportTable{
		Title:   "المشتريات حسب المورد",
		Headers: []string{"المورد", "أوامر شراء", "قيمة المطلوب", "قيمة المستلم", "قيمة لسه ما استلمتش"},
		Numeric: []bool{false, true, true, true, true},
		Empty:   "مفيش أوامر شراء في الفترة دي",
	}
	var totalCount int
	var totalOrdered, totalReceived money.Piaster
	for rows.Next() {
		var name string
		var count int
		var ordered, received int64
		if err := rows.Scan(&name, &count, &ordered, &received); err != nil {
			return OperationalReport{}, fmt.Errorf("scan report purchases summary: %w", err)
		}
		table.Rows = append(table.Rows, []string{
			name, fmt.Sprint(count), money.Piaster(ordered).String(),
			money.Piaster(received).String(), money.Piaster(ordered - received).String(),
		})
		totalCount += count
		totalOrdered += money.Piaster(ordered)
		totalReceived += money.Piaster(received)
	}
	if err := rows.Err(); err != nil {
		return OperationalReport{}, fmt.Errorf("report purchases summary: %w", err)
	}
	table.Total = []string{"الإجمالي", fmt.Sprint(totalCount), totalOrdered.String(),
		totalReceived.String(), (totalOrdered - totalReceived).String()}
	return OperationalReport{
		Tables: []ReportTable{table},
		Notes: []string{
			"القيم بسعر أمر الشراء (الكمية × سعر الوحدة) لأوامر اتعملت في الفترة، والمستلم هو اللي وصل فعلًا لحد دلوقتي. مفيش دفتر مدفوعات موردين، فاللي لسه ما استلمش قيمة بضاعة مش مستحق دفع.",
		},
	}, nil
}
