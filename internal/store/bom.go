package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"math/big"
	"strings"

	"printflow-go/internal/money"
	"printflow-go/internal/pricing"
)

// Product BOM + job profitability (EgyPrint item 4).
//
// REUSE, no parallel systems: the product is a pos_products row (the
// only product table — papers/finishing_services are catalog rows
// sold directly), the material is a papers row (the only stocked
// material; branch_stock from migration 016 is the only stock), the
// debit is the TransferStock guarded-UPDATE pattern, the job is the
// finalised invoice + its orders row, revenue/other-cost reuse the
// reports definitions (TotalsWithFee net+fee ex-VAT; pricing_json
// cost_piasters via pricingJSONCost).
//
// Consumption triggers (both, idempotent): finaliseTx (the job is
// committed and its order created there — POS checkout included) and
// SetStage entering جاهز للتسليم/تم التسليم (produced). The recipe
// is FROZEN at finalise into bom_recipe_snapshots (migration 046)
// and consumption reads only the snapshot: a BOM line added, edited
// or disabled after finalise applies to the NEXT job, never to this
// one at ready. Used lines can be edited/disabled for future jobs;
// delete of a consumed/snapshotted line stays refused.
// stock_consumptions UNIQUE(invoice_line_id,
// bom_line_id) makes every repeat — second finalise attempt, rework
// back-and-forward — a no-op. A BOM edited after consumption does
// not re-deduct the difference (the ledger row is the snapshot);
// delete of a consumed BOM line is refused so a delete+recreate
// cannot mint a second deduction for the same job line.
//
// GUARD DECISION (explicit): insufficient stock in the JOB's branch
// BLOCKS the finalise/stage move atomically with a validation error
// naming the paper and the shortfall — stock never goes negative
// (guarded debit + branch_stock CHECK qty>=0 backstop), and no
// partial deduction survives (one transaction). The alternative
// (deduct into negative / deduct what's available) was rejected: a
// silently wrong stock balance is worse than a refused finalise the
// operator can fix by receiving/transferring stock. A per-m2/
// per-linear BOM on a line without dimensions likewise blocks
// instead of silently deducting zero.
//
// The fixed basis is per invoice LINE (labelled «ثابت لكل بند
// فاتورة»): the same product on two lines of one invoice charges
// the fixed qty twice, and the line qty does not multiply it. It
// was labelled «ثابت للشغلانة» while always charging per line —
// the rule is unchanged, the label now says what happens.
//
// Sheets = ceil(bomQty x basisMultiplier x (1+waste%)) in exact
// integer arithmetic (qty_x10000, dimensions in mm, math/big for the
// product). Line qty/dimensions come from pricing_json (the Task 16
// convention: sized/POS lines store qty=1 x total, real qty and
// dimensions in the record; product_source/product_public_id link
// the catalog row — POS lines record them since this item).
// Material unit cost snapshots papers.price_per_sheet at deduction
// (the offset calculator's per-sheet cost basis).

// BOM consumption bases.
const (
	BOMBasisFixed     = "fixed"
	BOMBasisPerUnit   = "per_unit"
	BOMBasisPerM2     = "per_m2"
	BOMBasisPerLinear = "per_linear"
)

// BOMBasisLabel is the Arabic display name of a basis.
func BOMBasisLabel(basis string) string {
	switch basis {
	case BOMBasisFixed:
		return "ثابت لكل بند فاتورة"
	case BOMBasisPerUnit:
		return "لكل وحدة"
	case BOMBasisPerM2:
		return "لكل متر مربع"
	case BOMBasisPerLinear:
		return "لكل متر طولي"
	default:
		return basis
	}
}

func validBOMBasis(basis string) bool {
	switch basis {
	case BOMBasisFixed, BOMBasisPerUnit, BOMBasisPerM2, BOMBasisPerLinear:
		return true
	}
	return false
}

// BOMLine is one product_bom_lines row with display names resolved.
type BOMLine struct {
	ID              int64
	PublicID        string
	ProductID       int64
	ProductPublicID string
	ProductName     string
	PaperID         int64
	PaperPublicID   string
	PaperLabel      string
	Basis           string
	QtyX10000       int64 // sheets per basis unit x 10000
	WastePct        int
	BranchID        int64
	Active          bool
}

// Qty is sheets per basis unit as a float for display/forms.
func (b BOMLine) Qty() float64 { return float64(b.QtyX10000) / 10_000 }

// BOMLineInput is one create request. Qty is sheets per basis unit
// (fractions allowed, stored x10000 rounded half-up, min 0.0001).
type BOMLineInput struct {
	ProductPublicID string
	PaperPublicID   string
	Basis           string
	Qty             float64
	WastePct        int
}

// CreateBOMLine attaches a paper material to a POS product. The
// product must sit in the caller's branch scope (foreign = not
// found, the POS precedent); papers are tenant catalog. Duplicate
// (product, paper, basis) is a validation error.
func (s *Store) CreateBOMLine(ctx context.Context, in BOMLineInput, sc BranchScope, actorID int64) (BOMLine, error) {
	if !validBOMBasis(in.Basis) {
		return BOMLine{}, validationErrorf("طريقة الاستهلاك لازم تكون ثابت أو لكل وحدة أو لكل متر مربع أو لكل متر طولي")
	}
	if !(in.Qty > 0) || in.Qty > 1000 {
		return BOMLine{}, validationErrorf("كمية الخامة لازم تكون أكبر من صفر ولحد 1000 فرخ")
	}
	qtyX10000 := int64(math.Round(in.Qty * 10_000))
	if qtyX10000 <= 0 {
		return BOMLine{}, validationErrorf("كمية الخامة صغيرة قوي — أقل حاجة 0.0001 فرخ")
	}
	if in.WastePct < 0 || in.WastePct > 1000 {
		return BOMLine{}, validationErrorf("نسبة الهالك لازم تكون من 0 لـ 1000%%")
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return BOMLine{}, fmt.Errorf("begin create bom line: %w", err)
	}
	defer tx.Rollback()

	var productID, branchID int64
	var productName string
	// No active=1 filter: an unavailable product's BOM is prepared in
	// the catalog before it is switched on (availability gates
	// selling — POS grid/price resolve/shop — not recipe editing).
	err = tx.QueryRowContext(ctx,
		`SELECT id, name, branch_id FROM pos_products WHERE public_id = ?`,
		strings.TrimSpace(in.ProductPublicID)).Scan(&productID, &productName, &branchID)
	if errors.Is(err, sql.ErrNoRows) || (err == nil && !sc.CrossBranch && branchID != sc.BranchID) {
		return BOMLine{}, ErrPOSNotFound
	}
	if err != nil {
		return BOMLine{}, fmt.Errorf("bom product lookup: %w", err)
	}
	var paperID int64
	var kind string
	var gsm, widthMM, heightMM int
	err = tx.QueryRowContext(ctx,
		`SELECT id, kind, gsm, width_mm, height_mm FROM papers WHERE public_id = ?`,
		strings.TrimSpace(in.PaperPublicID)).Scan(&paperID, &kind, &gsm, &widthMM, &heightMM)
	if errors.Is(err, sql.ErrNoRows) {
		return BOMLine{}, validationErrorf("الخامة المختارة مش موجودة في الكتالوج")
	}
	if err != nil {
		return BOMLine{}, fmt.Errorf("bom paper lookup: %w", err)
	}
	publicID, err := newPublicID()
	if err != nil {
		return BOMLine{}, fmt.Errorf("generate bom public id: %w", err)
	}
	res, err := tx.ExecContext(ctx,
		`INSERT INTO product_bom_lines (public_id, product_id, paper_id, basis, qty_x10000, waste_pct, branch_id)
		 VALUES (?, ?, ?, ?, ?, ?, ?)`,
		publicID, productID, paperID, in.Basis, qtyX10000, in.WastePct, branchID)
	if err != nil {
		return BOMLine{}, posUniqueOrWrap(err, "الخامة دي مربوطة بالمنتج ده بنفس طريقة الاستهلاك قبل كده", "insert bom line")
	}
	id, _ := res.LastInsertId()
	if err := s.logCreateTx(ctx, tx, actorID, "bom.create", "product_bom_line", publicID, branchID); err != nil {
		return BOMLine{}, err
	}
	if err := tx.Commit(); err != nil {
		return BOMLine{}, fmt.Errorf("commit create bom line: %w", err)
	}
	return BOMLine{
		ID: id, PublicID: publicID, ProductID: productID,
		ProductPublicID: in.ProductPublicID, ProductName: productName,
		PaperID: paperID, PaperPublicID: in.PaperPublicID,
		PaperLabel: fmt.Sprintf("%s %d جرام (%d×%d مم)", kind, gsm, widthMM, heightMM),
		Basis:      in.Basis, QtyX10000: qtyX10000, WastePct: in.WastePct, BranchID: branchID, Active: true,
	}, nil
}

// ListBOMLines returns BOM lines visible under sc, product/paper
// names resolved, in product then id order.
func (s *Store) ListBOMLines(ctx context.Context, sc BranchScope) ([]BOMLine, error) {
	query := `SELECT b.id, b.public_id, b.product_id, p.public_id, p.name,
			b.paper_id, pa.public_id, pa.kind, pa.gsm, pa.width_mm, pa.height_mm,
			b.basis, b.qty_x10000, b.waste_pct, b.branch_id, b.active
		FROM product_bom_lines b
		JOIN pos_products p ON p.id = b.product_id
		JOIN papers pa ON pa.id = b.paper_id`
	var args []any
	if clause, cargs := BranchScopeClause(sc); clause != "" {
		query += " WHERE b." + clause
		args = append(args, cargs...)
	}
	rows, err := s.db.QueryContext(ctx, query+" ORDER BY p.name, b.id", args...)
	if err != nil {
		return nil, fmt.Errorf("list bom lines: %w", err)
	}
	defer rows.Close()
	var out []BOMLine
	for rows.Next() {
		var b BOMLine
		var active int
		var kind string
		var gsm, widthMM, heightMM int
		if err := rows.Scan(&b.ID, &b.PublicID, &b.ProductID, &b.ProductPublicID, &b.ProductName,
			&b.PaperID, &b.PaperPublicID, &kind, &gsm, &widthMM, &heightMM,
			&b.Basis, &b.QtyX10000, &b.WastePct, &b.BranchID, &active); err != nil {
			return nil, fmt.Errorf("scan bom line: %w", err)
		}
		b.PaperLabel = fmt.Sprintf("%s %d جرام (%d×%d مم)", kind, gsm, widthMM, heightMM)
		b.Active = active == 1
		out = append(out, b)
	}
	return out, rows.Err()
}

// DeleteBOMLine removes a BOM line in scope. A line already consumed
// by a job is refused (ledger FK + delete/recreate would otherwise
// allow a second deduction for the same job line).
func (s *Store) DeleteBOMLine(ctx context.Context, publicID string, sc BranchScope, actorID int64) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("begin delete bom line: %w", err)
	}
	defer tx.Rollback()
	var id, branchID int64
	err = tx.QueryRowContext(ctx,
		`SELECT id, branch_id FROM product_bom_lines WHERE public_id = ?`, publicID).Scan(&id, &branchID)
	if errors.Is(err, sql.ErrNoRows) || (err == nil && !sc.CrossBranch && branchID != sc.BranchID) {
		return ErrPOSNotFound
	}
	if err != nil {
		return fmt.Errorf("bom line lookup: %w", err)
	}
	var consumed int
	if err := tx.QueryRowContext(ctx,
		`SELECT COUNT(*) FROM stock_consumptions WHERE bom_line_id = ?`, id).Scan(&consumed); err != nil {
		return fmt.Errorf("bom consumption check: %w", err)
	}
	if consumed > 0 {
		return validationErrorf("سطر الخامة ده اتخصم بيه مخزون قبل كده — ماينفعش يتحذف عشان سجل الاستهلاك يفضل سليم، عطّله بدل الحذف")
	}
	var snapshotted int
	if err := tx.QueryRowContext(ctx,
		`SELECT COUNT(*) FROM bom_recipe_snapshots WHERE bom_line_id = ?`, id).Scan(&snapshotted); err != nil {
		return fmt.Errorf("bom snapshot check: %w", err)
	}
	if snapshotted > 0 {
		return validationErrorf("سطر الخامة ده داخل في وصفة شغلانة مقفولة — ماينفعش يتحذف، عطّله بدل الحذف")
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM product_bom_lines WHERE id = ?`, id); err != nil {
		return fmt.Errorf("delete bom line: %w", err)
	}
	if err := s.logCreateTx(ctx, tx, actorID, "bom.delete", "product_bom_line", publicID, branchID); err != nil {
		return err
	}
	return tx.Commit()
}

// validateBOMValues is the shared create/edit value validation.
func validateBOMValues(basis string, qty float64, wastePct int) (int64, error) {
	if !validBOMBasis(basis) {
		return 0, validationErrorf("طريقة الاستهلاك لازم تكون ثابت لكل بند فاتورة أو لكل وحدة أو لكل متر مربع أو لكل متر طولي")
	}
	if !(qty > 0) || qty > 1000 {
		return 0, validationErrorf("كمية الخامة لازم تكون أكبر من صفر ولحد 1000 فرخ")
	}
	qtyX10000 := int64(math.Round(qty * 10_000))
	if qtyX10000 <= 0 {
		return 0, validationErrorf("كمية الخامة صغيرة قوي — أقل حاجة 0.0001 فرخ")
	}
	if wastePct < 0 || wastePct > 1000 {
		return 0, validationErrorf("نسبة الهالك لازم تكون من 0 لـ 1000%%")
	}
	return qtyX10000, nil
}

// UpdateBOMLine edits a BOM line's paper/basis/qty/waste for FUTURE
// jobs. Allowed on a used line: past jobs hold their frozen recipe
// snapshot + consumption ledger, so nothing retroactive changes.
func (s *Store) UpdateBOMLine(ctx context.Context, publicID string, in BOMLineInput, sc BranchScope, actorID int64) (BOMLine, error) {
	qtyX10000, err := validateBOMValues(in.Basis, in.Qty, in.WastePct)
	if err != nil {
		return BOMLine{}, err
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return BOMLine{}, fmt.Errorf("begin update bom line: %w", err)
	}
	defer tx.Rollback()
	var id, branchID int64
	err = tx.QueryRowContext(ctx,
		`SELECT id, branch_id FROM product_bom_lines WHERE public_id = ?`, publicID).Scan(&id, &branchID)
	if errors.Is(err, sql.ErrNoRows) || (err == nil && !sc.CrossBranch && branchID != sc.BranchID) {
		return BOMLine{}, ErrPOSNotFound
	}
	if err != nil {
		return BOMLine{}, fmt.Errorf("bom line lookup: %w", err)
	}
	var paperID int64
	err = tx.QueryRowContext(ctx,
		`SELECT id FROM papers WHERE public_id = ?`, strings.TrimSpace(in.PaperPublicID)).Scan(&paperID)
	if errors.Is(err, sql.ErrNoRows) {
		return BOMLine{}, validationErrorf("الخامة المختارة مش موجودة في الكتالوج")
	}
	if err != nil {
		return BOMLine{}, fmt.Errorf("bom paper lookup: %w", err)
	}
	if _, err := tx.ExecContext(ctx,
		`UPDATE product_bom_lines SET paper_id = ?, basis = ?, qty_x10000 = ?, waste_pct = ? WHERE id = ?`,
		paperID, in.Basis, qtyX10000, in.WastePct, id); err != nil {
		return BOMLine{}, posUniqueOrWrap(err, "الخامة دي مربوطة بالمنتج ده بنفس طريقة الاستهلاك قبل كده", "update bom line")
	}
	if err := s.logCreateTx(ctx, tx, actorID, "bom.update", "product_bom_line", publicID, branchID); err != nil {
		return BOMLine{}, err
	}
	if err := tx.Commit(); err != nil {
		return BOMLine{}, fmt.Errorf("commit update bom line: %w", err)
	}
	lines, err := s.ListBOMLines(ctx, sc)
	if err != nil {
		return BOMLine{}, err
	}
	for _, l := range lines {
		if l.PublicID == publicID {
			return l, nil
		}
	}
	return BOMLine{}, ErrPOSNotFound
}

// SetBOMLineActive disables/enables a BOM line for future jobs
// (the alternative to deleting a used line, which stays refused).
func (s *Store) SetBOMLineActive(ctx context.Context, publicID string, active bool, sc BranchScope, actorID int64) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("begin bom active: %w", err)
	}
	defer tx.Rollback()
	var id, branchID int64
	err = tx.QueryRowContext(ctx,
		`SELECT id, branch_id FROM product_bom_lines WHERE public_id = ?`, publicID).Scan(&id, &branchID)
	if errors.Is(err, sql.ErrNoRows) || (err == nil && !sc.CrossBranch && branchID != sc.BranchID) {
		return ErrPOSNotFound
	}
	if err != nil {
		return fmt.Errorf("bom line lookup: %w", err)
	}
	activeInt := 0
	action := "bom.disable"
	if active {
		activeInt = 1
		action = "bom.enable"
	}
	if _, err := tx.ExecContext(ctx,
		`UPDATE product_bom_lines SET active = ? WHERE id = ?`, activeInt, id); err != nil {
		return fmt.Errorf("set bom active: %w", err)
	}
	if err := s.logCreateTx(ctx, tx, actorID, action, "product_bom_line", publicID, branchID); err != nil {
		return err
	}
	return tx.Commit()
}

// bomLineRecord is the pricing_json slice consumption reads: the
// catalog link plus real qty/dimensions (sized cm fields and POS
// metre fields both occur in stored records).
type bomLineRecord struct {
	ProductSource   string   `json:"product_source"`
	ProductPublicID string   `json:"product_public_id"`
	Qty             *float64 `json:"qty"`
	LengthCm        *float64 `json:"length_cm"`
	WidthCm         *float64 `json:"width_cm"`
	WidthM          *float64 `json:"width_m"`
	HeightM         *float64 `json:"height_m"`
	LengthM         *float64 `json:"length_m"`
}

// dimsMM resolves (lengthMM, widthMM) from whichever dimension
// fields the record carries; 0 = absent.
func (r bomLineRecord) dimsMM() (lengthMM, widthMM int64) {
	cmToMM := func(cm *float64) int64 {
		if cm == nil || !(*cm > 0) {
			return 0
		}
		return int64(math.Round(*cm * 10))
	}
	mToMM := func(m *float64) int64 {
		if m == nil || !(*m > 0) {
			return 0
		}
		return int64(math.Round(*m * 1000))
	}
	lengthMM = cmToMM(r.LengthCm)
	if lengthMM == 0 {
		lengthMM = mToMM(r.LengthM)
	}
	if lengthMM == 0 {
		lengthMM = mToMM(r.HeightM) // POS area: width_m x height_m
	}
	widthMM = cmToMM(r.WidthCm)
	if widthMM == 0 {
		widthMM = mToMM(r.WidthM)
	}
	return lengthMM, widthMM
}

// bomSheets computes whole sheets to deduct:
// ceil(qtyX10000/10000 x multiplier x (100+waste)/100), exact
// integer arithmetic. ok=false when a dimension the basis needs is
// absent (caller blocks rather than deducting zero).
func bomSheets(basis string, qtyX10000 int64, wastePct int, lineQty, lengthMM, widthMM int64) (int64, bool) {
	multNum := big.NewInt(1)
	multDen := big.NewInt(1)
	switch basis {
	case BOMBasisFixed:
	case BOMBasisPerUnit:
		multNum.SetInt64(lineQty)
	case BOMBasisPerM2:
		if lengthMM <= 0 || widthMM <= 0 {
			return 0, false
		}
		// total m2 = lineQty x lengthMM x widthMM / 1e6
		multNum.SetInt64(lineQty)
		multNum.Mul(multNum, big.NewInt(lengthMM))
		multNum.Mul(multNum, big.NewInt(widthMM))
		multDen.SetInt64(1_000_000)
	case BOMBasisPerLinear:
		if lengthMM <= 0 {
			return 0, false
		}
		// total linear m = lineQty x lengthMM / 1000
		multNum.SetInt64(lineQty)
		multNum.Mul(multNum, big.NewInt(lengthMM))
		multDen.SetInt64(1000)
	default:
		return 0, false
	}
	num := big.NewInt(qtyX10000)
	num.Mul(num, multNum)
	num.Mul(num, big.NewInt(int64(100+wastePct)))
	den := big.NewInt(10_000)
	den.Mul(den, multDen)
	den.Mul(den, big.NewInt(100))
	// ceil for positive num/den
	q, rem := new(big.Int).QuoRem(num, den, new(big.Int))
	if rem.Sign() > 0 {
		q.Add(q, big.NewInt(1))
	}
	if !q.IsInt64() || q.Int64() <= 0 {
		return 0, false
	}
	return q.Int64(), true
}

// consumeBOMTx deducts every not-yet-consumed BOM line of the
// invoice's product lines from the invoice branch's branch_stock,
// inside the caller's transaction (finalise / produced stage), and
// writes the ledger rows. Already-consumed (line, bom) pairs are
// skipped — that is the idempotency. Any shortfall or missing
// dimension returns a validation error and the caller rolls back:
// no partial deduction, stock never negative.
// freeze=true only from finaliseTx: snapshot the live active
// recipe first, then consume it. freeze=false (produced stage)
// consumes the frozen snapshot only.
func consumeBOMTx(ctx context.Context, tx *sql.Tx, invoiceID int64, freeze bool) error {
	var branchID int64
	var status string
	err := tx.QueryRowContext(ctx,
		`SELECT branch_id, status FROM invoices WHERE id = ?`, invoiceID).Scan(&branchID, &status)
	if errors.Is(err, sql.ErrNoRows) {
		return nil // no invoice (order without one): nothing to consume
	}
	if err != nil {
		return fmt.Errorf("bom invoice lookup: %w", err)
	}
	if status != InvoiceStatusFinalised {
		return nil // drafts never consume; finalise is the trigger
	}
	var orderID sql.NullInt64
	if err := tx.QueryRowContext(ctx,
		`SELECT id FROM orders WHERE invoice_id = ?`, invoiceID).Scan(&orderID); err != nil && !errors.Is(err, sql.ErrNoRows) {
		return fmt.Errorf("bom order lookup: %w", err)
	}

	lines, err := tx.QueryContext(ctx,
		`SELECT id, qty, pricing_json FROM invoice_lines WHERE invoice_id = ? ORDER BY id`, invoiceID)
	if err != nil {
		return fmt.Errorf("bom invoice lines: %w", err)
	}
	type invLine struct {
		id          int64
		qty         int64
		pricingJSON string
	}
	var invLines []invLine
	for lines.Next() {
		var l invLine
		if err := lines.Scan(&l.id, &l.qty, &l.pricingJSON); err != nil {
			lines.Close()
			return fmt.Errorf("scan bom invoice line: %w", err)
		}
		invLines = append(invLines, l)
	}
	if err := lines.Err(); err != nil {
		lines.Close()
		return fmt.Errorf("bom invoice lines: %w", err)
	}
	lines.Close()

	if freeze {
		for _, l := range invLines {
			var rec bomLineRecord
			if err := json.Unmarshal([]byte(l.pricingJSON), &rec); err != nil {
				continue
			}
			if rec.ProductSource != POSSourceProduct || strings.TrimSpace(rec.ProductPublicID) == "" {
				continue
			}
			if _, err := tx.ExecContext(ctx,
				`INSERT OR IGNORE INTO bom_recipe_snapshots
				 (invoice_id, invoice_line_id, bom_line_id, product_id, paper_id, basis, qty_x10000, waste_pct, branch_id)
				 SELECT ?, ?, b.id, b.product_id, b.paper_id, b.basis, b.qty_x10000, b.waste_pct, ?
				 FROM product_bom_lines b
				 JOIN pos_products p ON p.id = b.product_id
				 WHERE p.public_id = ? AND b.active = 1`,
				invoiceID, l.id, branchID, strings.TrimSpace(rec.ProductPublicID)); err != nil {
				return fmt.Errorf("freeze bom recipe: %w", err)
			}
		}
	}

	for _, l := range invLines {
		var rec bomLineRecord
		if err := json.Unmarshal([]byte(l.pricingJSON), &rec); err != nil {
			continue // malformed record: no product link to consume
		}
		if rec.ProductSource != POSSourceProduct || strings.TrimSpace(rec.ProductPublicID) == "" {
			continue // calculator/custom/paper/finishing line: no BOM
		}
		lineQty := l.qty
		if rec.Qty != nil && *rec.Qty > 0 {
			lineQty = int64(math.Round(*rec.Qty))
		}
		if lineQty <= 0 {
			lineQty = 1
		}
		lengthMM, widthMM := rec.dimsMM()

		bomRows, err := tx.QueryContext(ctx,
			`SELECT b.bom_line_id, b.paper_id, b.basis, b.qty_x10000, b.waste_pct,
			        pa.kind, pa.gsm, pa.price_per_sheet, b.product_id, p.name
			 FROM bom_recipe_snapshots b
			 JOIN papers pa ON pa.id = b.paper_id
			 JOIN pos_products p ON p.id = b.product_id
			 WHERE b.invoice_line_id = ? ORDER BY b.id`, l.id)
		if err != nil {
			return fmt.Errorf("bom lines for product: %w", err)
		}
		type bomRow struct {
			id, paperID, qtyX10000, unitCost, productID int64
			basis, paperLabel, productName              string
			wastePct                                    int
		}
		var boms []bomRow
		for bomRows.Next() {
			var b bomRow
			var kind string
			var gsm int
			if err := bomRows.Scan(&b.id, &b.paperID, &b.basis, &b.qtyX10000, &b.wastePct, &kind, &gsm, &b.unitCost, &b.productID, &b.productName); err != nil {
				bomRows.Close()
				return fmt.Errorf("scan bom line: %w", err)
			}
			b.paperLabel = fmt.Sprintf("%s %d جرام", kind, gsm)
			boms = append(boms, b)
		}
		if err := bomRows.Err(); err != nil {
			bomRows.Close()
			return fmt.Errorf("bom lines for product: %w", err)
		}
		bomRows.Close()

		for _, b := range boms {
			var already int
			if err := tx.QueryRowContext(ctx,
				`SELECT COUNT(*) FROM stock_consumptions WHERE invoice_line_id = ? AND bom_line_id = ?`,
				l.id, b.id).Scan(&already); err != nil {
				return fmt.Errorf("bom already-consumed check: %w", err)
			}
			if already > 0 {
				continue
			}
			sheets, ok := bomSheets(b.basis, b.qtyX10000, b.wastePct, lineQty, lengthMM, widthMM)
			if !ok {
				return validationErrorf("خامة %s لمنتج %s بتتحسب %s بس بند الفاتورة مالوش مقاس — راجع مقاس البند أو طريقة استهلاك الخامة",
					b.paperLabel, b.productName, BOMBasisLabel(b.basis))
			}
			// Guarded debit (TransferStock pattern): the job's
			// branch only, never below zero.
			res, err := tx.ExecContext(ctx,
				`UPDATE branch_stock SET qty = qty - ?
				 WHERE paper_id = ? AND branch_id = ? AND qty >= ?`,
				sheets, b.paperID, branchID, sheets)
			if err != nil {
				return fmt.Errorf("bom stock debit: %w", err)
			}
			affected, err := res.RowsAffected()
			if err != nil {
				return fmt.Errorf("bom stock debit rows: %w", err)
			}
			if affected == 0 {
				var have int64
				_ = tx.QueryRowContext(ctx,
					`SELECT COALESCE((SELECT qty FROM branch_stock WHERE paper_id = ? AND branch_id = ?), 0)`,
					b.paperID, branchID).Scan(&have)
				return validationErrorf("مخزون %s في الفرع مش كافي لشغلانة %s: محتاج %s والموجود %d — استلم أو حوّل مخزون الأول",
					b.paperLabel, b.productName, pricing.ArabicCountLabel(int(sheets), "فرخ", "فرخان", "أفرخ"), have)
			}
			publicID, err := newPublicID()
			if err != nil {
				return fmt.Errorf("generate consumption public id: %w", err)
			}
			var orderArg any
			if orderID.Valid {
				orderArg = orderID.Int64
			}
			if _, err := tx.ExecContext(ctx,
				`INSERT INTO stock_consumptions
				 (public_id, order_id, invoice_id, invoice_line_id, bom_line_id, product_id, paper_id, branch_id, basis, qty_sheets, unit_cost, total_cost)
				 VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
				publicID, orderArg, invoiceID, l.id, b.id, b.productID, b.paperID, branchID,
				b.basis, sheets, b.unitCost, sheets*b.unitCost); err != nil {
				return fmt.Errorf("insert stock consumption: %w", err)
			}
			// Stock ledger (053): the guarded debit above is a
			// 'consumption' movement; balance_after reads back the
			// debited branch balance and the display total is
			// recomputed from branch balances.
			var balanceAfter int
			if err := tx.QueryRowContext(ctx,
				`SELECT COALESCE((SELECT qty FROM branch_stock WHERE paper_id = ? AND branch_id = ?), 0)`,
				b.paperID, branchID).Scan(&balanceAfter); err != nil {
				return fmt.Errorf("read stock balance after consumption: %w", err)
			}
			if _, err := tx.ExecContext(ctx,
				`UPDATE papers SET stock_sheets =
				   COALESCE((SELECT SUM(qty) FROM branch_stock WHERE paper_id = ?), 0)
				 WHERE id = ?`, b.paperID, b.paperID); err != nil {
				return fmt.Errorf("recompute paper stock total: %w", err)
			}
			if err := insertStockLedgerTx(ctx, tx, &StockMovement{
				PaperID: b.paperID, BranchID: branchID, Kind: StockConsumption,
				Delta: -int(sheets), BalanceAfter: balanceAfter,
				Reason: "استهلاك خامة لمنتج " + b.productName,
			}); err != nil {
				return err
			}
		}
	}
	return nil
}

// JobProfit is one finalised job's profitability on the SAME
// cost-known basis as MonthlySummary's gross profit: a line is
// cost-known when pricing_json carries a usable TRUE cost
// (pricingJSONCost) or BOM material was actually deducted for it
// (stock_consumptions); a line with neither is cost-unknown —
// counted in OtherUnknownLines with its gross subtotal in
// UnknownSubtotal and EXCLUDED from Revenue, Refunds and Profit,
// never counted at zero cost (an unknown-cost POS sale is not
// 100% margin). Revenue is the cost-known lines' gross (base
// currency, converted per line like MonthlySummary) minus their
// knownGrossShare of the invoice discount plus their share of
// the stored POS fee; Refunds is their share of POS refunds at
// the ex-VAT refundExVAT basis. MaterialCost is the BOM material
// deducted on cost-known lines and OtherCost the pricing_json
// TRUE cost less only the paper_cost_piasters part that deducted
// material actually replaced (same line first, then the invoice's
// remaining consumed material as the cap — an offset job consumes
// no BOM stock, so its paper cost stays in full; paper is neither
// counted twice nor made to vanish). Profit = Revenue - Refunds
// - MaterialCost - OtherCost, so job totals for a period equal
// MonthlySummary GrossProfit for the same invoices. A job with
// CostKnownLines 0 and unknown lines has no known profit at all:
// Profit 0 there means "excluded/unknown", and the page shows it
// as unknown, not as a zero-cost result.
type JobProfit struct {
	InvoiceID       int64
	InvoicePublicID string
	Number          string
	CustomerName    string
	BranchID        int64
	Revenue         money.Piaster
	// Refunds is the cost-known share of POS refunds against this
	// invoice at their ex-VAT share (refund paid back incl.
	// VAT+fee, scaled by full Revenue/Grand, then allocated to
	// cost-known lines by knownGrossShare), deducted from profit.
	// Material/other costs stay: a refund returns money, not
	// consumed stock.
	Refunds           money.Piaster
	MaterialCost      money.Piaster
	OtherCost         money.Piaster
	Profit            money.Piaster
	ConsumedSheets    int64
	CostKnownLines    int
	OtherUnknownLines int
	// UnknownSubtotal is the unknown-cost lines' GROSS subtotal
	// (qty x unit_price, base currency, before discount/VAT) —
	// MonthlySummary's CostUnknownSubtotal basis.
	UnknownSubtotal money.Piaster
}

// JobProfitTotals aggregates JobProfit rows.
type JobProfitTotals struct {
	Jobs              int
	Revenue           money.Piaster
	Refunds           money.Piaster
	MaterialCost      money.Piaster
	OtherCost         money.Piaster
	Profit            money.Piaster
	ConsumedSheets    int64
	CostKnownLines    int
	OtherUnknownLines int
	UnknownSubtotal   money.Piaster
}

// JobProfitability lists finalised jobs in the inclusive period
// under branch scope sc (same period/scope conventions as
// MonthlySummary), newest invoice first, with totals.
func (s *Store) JobProfitability(ctx context.Context, sc BranchScope, from, to string) ([]JobProfit, JobProfitTotals, error) {
	if _, _, err := parseReportPeriod(from, to); err != nil {
		return nil, JobProfitTotals{}, err
	}
	scopeClause := ""
	var scopeArgs []any
	if clause, cargs := BranchScopeClause(sc); clause != "" {
		scopeClause = " AND i." + clause
		scopeArgs = cargs
	}
	rows, err := s.db.QueryContext(ctx,
		`SELECT i.id, i.public_id, COALESCE(i.number, ''), COALESCE(c.name, ''),
		        i.branch_id, i.discount_pct, i.fee_amount, i.vat_bps, i.exchange_rate_micro,
		        COALESCE((SELECT SUM(qty * unit_price) FROM invoice_lines WHERE invoice_id = i.id), 0),
		        COALESCE((SELECT SUM(qty_sheets) FROM stock_consumptions WHERE invoice_id = i.id), 0),
		        COALESCE((SELECT SUM(amount) FROM pos_sales WHERE invoice_id = i.id AND kind = 'refund'), 0)
		 FROM invoices i LEFT JOIN customers c ON c.id = i.customer_id
		 WHERE i.status = ? AND date(i.created_at, 'localtime') BETWEEN ? AND ?`+scopeClause+`
		 ORDER BY i.id DESC`,
		append([]any{InvoiceStatusFinalised, from, to}, scopeArgs...)...)
	if err != nil {
		return nil, JobProfitTotals{}, fmt.Errorf("job profitability invoices: %w", err)
	}
	// Per-invoice inputs the line pass and the known-share
	// allocation need after the rows are scanned.
	type invoiceInput struct {
		discountPct int
		vatBps      int
		rateMicro   int64
		fee         int64
		gross       int64 // invoice currency, before discount
		refunded    int64 // POS refunds incl. VAT+fee
	}
	inputs := map[int64]*invoiceInput{}
	var jobs []JobProfit
	byID := map[int64]*JobProfit{}
	for rows.Next() {
		var j JobProfit
		in := &invoiceInput{}
		var sheets int64
		if err := rows.Scan(&j.InvoiceID, &j.InvoicePublicID, &j.Number, &j.CustomerName,
			&j.BranchID, &in.discountPct, &in.fee, &in.vatBps, &in.rateMicro, &in.gross, &sheets, &in.refunded); err != nil {
			rows.Close()
			return nil, JobProfitTotals{}, fmt.Errorf("scan job profit: %w", err)
		}
		j.ConsumedSheets = sheets
		inputs[j.InvoiceID] = in
		jobs = append(jobs, j)
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return nil, JobProfitTotals{}, fmt.Errorf("job profitability invoices: %w", err)
	}
	rows.Close()
	for i := range jobs {
		byID[jobs[i].InvoiceID] = &jobs[i]
	}

	// Line pass, mirroring MonthlySummary's summarySales: classify
	// each line cost-known (pricing cost or a BOM deduction) or
	// unknown/excluded, accumulate the known/gross subtotals behind
	// the allocation, and the effective-cost parts. paper_cost is
	// removed only where stock_consumptions actually replaced that
	// paper: material consumed on the SAME line first, then any
	// remaining consumed material on the invoice caps further
	// removal. No consumption (offset-only job) removes nothing —
	// its paper is a real cost, and removing it unconditionally
	// overstated profit by the paper amount.
	type otherCostAcc struct {
		cost           int64 // sum of true line costs (pricingJSONCost)
		replaced       int64 // paper replaced by same-line consumption
		remainingPaper int64 // paper not yet replaced, awaiting the invoice cap
		material       int64 // BOM material deducted on cost-known lines
		knownGross     int64 // cost-known lines' gross, base currency
		grossBase      int64 // all lines' gross, base currency
	}
	accByInvoice := map[int64]*otherCostAcc{}
	lineRows, err := s.db.QueryContext(ctx,
		`SELECT l.invoice_id, l.qty, l.unit_price, l.pricing_json,
		        COALESCE((SELECT SUM(total_cost) FROM stock_consumptions WHERE invoice_line_id = l.id), 0),
		        (SELECT COUNT(*) FROM stock_consumptions WHERE invoice_line_id = l.id)
		 FROM invoice_lines l JOIN invoices i ON i.id = l.invoice_id
		 WHERE i.status = ? AND date(i.created_at, 'localtime') BETWEEN ? AND ?`+scopeClause+`
		 ORDER BY l.invoice_id, l.id`,
		append([]any{InvoiceStatusFinalised, from, to}, scopeArgs...)...)
	if err != nil {
		return nil, JobProfitTotals{}, fmt.Errorf("job profitability lines: %w", err)
	}
	defer lineRows.Close()
	for lineRows.Next() {
		var invoiceID, unitPrice, lineMaterial int64
		var qty, consumptions int
		var pricingJSON string
		if err := lineRows.Scan(&invoiceID, &qty, &unitPrice, &pricingJSON, &lineMaterial, &consumptions); err != nil {
			return nil, JobProfitTotals{}, fmt.Errorf("scan job profit line: %w", err)
		}
		j := byID[invoiceID]
		if j == nil {
			continue
		}
		acc := accByInvoice[invoiceID]
		if acc == nil {
			acc = &otherCostAcc{}
			accByInvoice[invoiceID] = acc
		}
		// Base currency per line at the invoice snapshot rate,
		// exactly like MonthlySummary; pricing_json cost is
		// already base, never converted.
		lineBase := money.ConvertMinor(money.Piaster(int64(qty)*unitPrice), inputs[invoiceID].rateMicro)
		acc.grossBase += int64(lineBase)
		cost, costOK := pricingJSONCost(pricingJSON)
		if !costOK && consumptions == 0 {
			// No pricing cost and no BOM deduction: honestly
			// unknown, excluded from revenue/profit with its
			// subtotal reported — never counted at zero cost.
			j.OtherUnknownLines++
			j.UnknownSubtotal += lineBase
			continue
		}
		j.CostKnownLines++
		acc.knownGross += int64(lineBase)
		acc.material += lineMaterial
		if !costOK {
			continue // BOM material is this line's whole known cost
		}
		acc.cost += cost
		var record struct {
			PaperCostPiasters *int64 `json:"paper_cost_piasters"`
		}
		if err := json.Unmarshal([]byte(pricingJSON), &record); err == nil &&
			record.PaperCostPiasters != nil && *record.PaperCostPiasters > 0 {
			paper := *record.PaperCostPiasters
			if paper > cost {
				paper = cost // paper is part of cost; never remove more
			}
			replaced := paper
			if lineMaterial < replaced {
				replaced = lineMaterial
			}
			if replaced < 0 {
				replaced = 0
			}
			acc.replaced += replaced
			acc.remainingPaper += paper - replaced
		}
	}
	if err := lineRows.Err(); err != nil {
		return nil, JobProfitTotals{}, fmt.Errorf("job profitability lines: %w", err)
	}
	for i := range jobs {
		in := inputs[jobs[i].InvoiceID]
		acc := accByInvoice[jobs[i].InvoiceID]
		if acc == nil {
			acc = &otherCostAcc{}
		}
		// Invoice cap: material consumed on lines with no paper
		// record (e.g. the BOM product line itself) can replace
		// paper recorded on another line of the same job, but
		// total removal never exceeds material actually consumed
		// on cost-known lines (MonthlySummary's pool).
		pool := acc.material - acc.replaced
		if pool < 0 {
			pool = 0
		}
		extra := acc.remainingPaper
		if pool < extra {
			extra = pool
		}
		jobs[i].MaterialCost = money.Piaster(acc.material)
		jobs[i].OtherCost = money.Piaster(acc.cost - acc.replaced - extra)
		// Cost-known revenue/refunds: the same allocation
		// MonthlySummary applies to discount, fee and refunds, so
		// an unknown-only job contributes 0 — excluded, with its
		// unknown subtotal shown — not zero-cost profit.
		invTotals := TotalsWithFeeVAT(money.Piaster(in.gross), in.discountPct, money.Piaster(in.fee), in.vatBps)
		jobs[i].Revenue = money.Piaster(acc.knownGross) -
			knownGrossShare(money.ConvertMinor(invTotals.Discount, in.rateMicro), acc.knownGross, acc.grossBase) +
			knownGrossShare(money.ConvertMinor(invTotals.Fee, in.rateMicro), acc.knownGross, acc.grossBase)
		fullRevenue := money.ConvertMinor(invTotals.Net+invTotals.Fee, in.rateMicro)
		jobs[i].Refunds = knownGrossShare(
			refundExVAT(money.Piaster(in.refunded), fullRevenue, money.ConvertMinor(invTotals.Grand, in.rateMicro)),
			acc.knownGross, acc.grossBase)
	}

	var totals JobProfitTotals
	for i := range jobs {
		jobs[i].Profit = jobs[i].Revenue - jobs[i].Refunds - jobs[i].MaterialCost - jobs[i].OtherCost
		totals.Jobs++
		totals.Revenue += jobs[i].Revenue
		totals.Refunds += jobs[i].Refunds
		totals.MaterialCost += jobs[i].MaterialCost
		totals.OtherCost += jobs[i].OtherCost
		totals.Profit += jobs[i].Profit
		totals.ConsumedSheets += jobs[i].ConsumedSheets
		totals.CostKnownLines += jobs[i].CostKnownLines
		totals.OtherUnknownLines += jobs[i].OtherUnknownLines
		totals.UnknownSubtotal += jobs[i].UnknownSubtotal
	}
	return jobs, totals, nil
}

// refundExVAT scales a POS refund (money handed back, incl. VAT
// and fee — the pos_sales amount basis) to the ex-VAT revenue
// basis profitability uses: refund x revenue / grand, half-up,
// capped at revenue (a full refund deducts exactly the revenue;
// inconsistent rows can never deduct more than was earned).
func refundExVAT(refund, revenue, grand money.Piaster) money.Piaster {
	if refund <= 0 || revenue <= 0 {
		return 0
	}
	if grand <= 0 || refund >= grand {
		return revenue
	}
	num := big.NewInt(int64(refund))
	num.Mul(num, big.NewInt(int64(revenue)))
	den := big.NewInt(int64(grand))
	num.Add(num, new(big.Int).Div(den, big.NewInt(2))) // half-up
	out := money.Piaster(new(big.Int).Div(num, den).Int64())
	if out > revenue {
		return revenue
	}
	return out
}
