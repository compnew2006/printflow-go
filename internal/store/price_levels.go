package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"strings"

	"printflow-go/internal/money"
	"printflow-go/internal/pricing"
)

// Price levels + by-size lines (EgyPrint item 3).
//
// A customer carries a price level (retail/trade/wholesale, migration
// 044); catalog rows (POS products, papers per size, finishing
// services) carry optional trade/wholesale prices beside the retail
// price. When a line names a catalog product, its price is resolved
// HERE from the DB at the customer's level — a form-posted price is
// ignored for product lines, exactly like POS grid lines. Sized
// totals reuse pricing.AreaCost/LinearCost (which reuse OutdoorCost);
// invoice VAT/discount still come from TotalsFor over stored lines.

const (
	PriceLevelRetail    = "retail"
	PriceLevelTrade     = "trade"
	PriceLevelWholesale = "wholesale"
)

// ValidPriceLevel reports whether level is a known level ("" means
// retail, the default for walk-ins and legacy rows).
func ValidPriceLevel(level string) bool {
	switch level {
	case "", PriceLevelRetail, PriceLevelTrade, PriceLevelWholesale:
		return true
	}
	return false
}

// PriceLevelLabel is the Arabic display name of a level.
func PriceLevelLabel(level string) string {
	switch level {
	case PriceLevelTrade:
		return "تجاري"
	case PriceLevelWholesale:
		return "جملة"
	default:
		return "قطاعي"
	}
}

// ResolveLevelPrice picks the price for level, falling back to the
// retail price when that level's price is unset (NULL in the DB).
func ResolveLevelPrice(retail money.Piaster, trade, wholesale *money.Piaster, level string) money.Piaster {
	switch level {
	case PriceLevelTrade:
		if trade != nil {
			return *trade
		}
	case PriceLevelWholesale:
		if wholesale != nil {
			return *wholesale
		}
	}
	return retail
}

func levelPtr(v sql.NullInt64) *money.Piaster {
	if !v.Valid {
		return nil
	}
	p := money.Piaster(v.Int64)
	return &p
}

// SetCustomerPriceLevel updates a customer's level (customers.edit at
// the handler) with an activity entry in the same transaction.
func (s *Store) SetCustomerPriceLevel(ctx context.Context, publicID, level string, actorID, branchID int64) error {
	if !ValidPriceLevel(level) || level == "" {
		return validationErrorf("مستوى السعر لازم يكون قطاعي أو تجاري أو جملة")
	}
	if branchID <= 0 {
		branchID = 1
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("begin set price level: %w", err)
	}
	defer tx.Rollback()
	res, err := tx.ExecContext(ctx,
		`UPDATE customers SET price_level = ? WHERE public_id = ?`, level, publicID)
	if err != nil {
		return fmt.Errorf("set price level: %w", err)
	}
	if affected, _ := res.RowsAffected(); affected == 0 {
		return ErrCustomerNotFound
	}
	if err := s.LogTx(ctx, tx, actorID, "customer.price_level", "customer", publicID, branchID); err != nil {
		return err
	}
	return tx.Commit()
}

// CustomerPriceLevel reads a customer's level by row id (0 = walk-in
// = retail). A missing customer is retail too — line pricing never
// invents a discount for an unknown id; existence is validated by
// the customer-link paths themselves.
func (s *Store) CustomerPriceLevel(ctx context.Context, customerID int64) string {
	if customerID <= 0 {
		return PriceLevelRetail
	}
	var level string
	if err := s.db.QueryRowContext(ctx,
		`SELECT price_level FROM customers WHERE id = ?`, customerID).Scan(&level); err != nil {
		return PriceLevelRetail
	}
	if !ValidPriceLevel(level) || level == "" {
		return PriceLevelRetail
	}
	return level
}

// CatalogPrice is a catalog row resolved at one price level.
type CatalogPrice struct {
	Name      string
	Kind      string // unit | area | linear (papers/finishing: unit)
	Price     money.Piaster
	MinAreaM2 float64
}

// ResolveCatalogPrice reads a grid/catalog row (POSSourceProduct /
// Paper / Finishing) and resolves its price at level. A POS product
// outside branchID reads as not-found (branch rule, POS precedent);
// papers/finishing are tenant catalog. ErrPOSNotFound when absent.
func (s *Store) ResolveCatalogPrice(ctx context.Context, source, publicID, level string, branchID int64) (CatalogPrice, error) {
	if !ValidPriceLevel(level) {
		return CatalogPrice{}, validationErrorf("مستوى السعر مش معروف")
	}
	switch source {
	case POSSourceProduct:
		var name, kind string
		var price, rowBranch, minArea int64
		var trade, wholesale sql.NullInt64
		err := s.db.QueryRowContext(ctx,
			`SELECT name, kind, price, price_trade, price_wholesale, min_area_x10000, branch_id
			 FROM pos_products WHERE public_id = ? AND active = 1`, publicID,
		).Scan(&name, &kind, &price, &trade, &wholesale, &minArea, &rowBranch)
		if errors.Is(err, sql.ErrNoRows) || (err == nil && branchID > 0 && rowBranch != branchID) {
			return CatalogPrice{}, ErrPOSNotFound
		}
		if err != nil {
			return CatalogPrice{}, fmt.Errorf("resolve pos product price: %w", err)
		}
		return CatalogPrice{
			Name: name, Kind: kind,
			Price:     ResolveLevelPrice(money.Piaster(price), levelPtr(trade), levelPtr(wholesale), level),
			MinAreaM2: float64(minArea) / 10_000,
		}, nil
	case POSSourcePaper:
		var kind string
		var gsm, widthMM, heightMM int
		var price int64
		var trade, wholesale sql.NullInt64
		err := s.db.QueryRowContext(ctx,
			`SELECT kind, gsm, width_mm, height_mm, price_per_sheet, price_trade, price_wholesale
			 FROM papers WHERE public_id = ?`, publicID,
		).Scan(&kind, &gsm, &widthMM, &heightMM, &price, &trade, &wholesale)
		if errors.Is(err, sql.ErrNoRows) {
			return CatalogPrice{}, ErrPOSNotFound
		}
		if err != nil {
			return CatalogPrice{}, fmt.Errorf("resolve paper price: %w", err)
		}
		return CatalogPrice{
			Name:  fmt.Sprintf("ورق %s %d جرام (%d×%d مم)", kind, gsm, widthMM, heightMM),
			Kind:  POSProductUnit,
			Price: ResolveLevelPrice(money.Piaster(price), levelPtr(trade), levelPtr(wholesale), level),
		}, nil
	case POSSourceFinishing:
		var label, basis string
		var rate int64
		var trade, wholesale sql.NullInt64
		err := s.db.QueryRowContext(ctx,
			`SELECT label, basis, rate, price_trade, price_wholesale
			 FROM finishing_services WHERE public_id = ?`, publicID,
		).Scan(&label, &basis, &rate, &trade, &wholesale)
		if errors.Is(err, sql.ErrNoRows) {
			return CatalogPrice{}, ErrPOSNotFound
		}
		if err != nil {
			return CatalogPrice{}, fmt.Errorf("resolve finishing price: %w", err)
		}
		return CatalogPrice{
			Name:  label + " (" + finishingBasisLabel(basis) + ")",
			Kind:  POSProductUnit,
			Price: ResolveLevelPrice(money.Piaster(rate), levelPtr(trade), levelPtr(wholesale), level),
		}, nil
	}
	return CatalogPrice{}, validationErrorf("مصدر المنتج مش معروف")
}

// Sized line modes.
const (
	SizedModeUnit   = "unit"
	SizedModeArea   = "area"
	SizedModeLinear = "linear"
)

// SizedLineInput is one by-size (or unit) line for an invoice draft
// or a quotation. UnitPrice is piasters per m² (area), per linear
// metre (linear) or per piece (unit) — and is IGNORED when
// ProductPublicID names a catalog row: the price then comes from
// the DB at the customer's level, and the product min-area is a
// floor (effective min = max(posted MinAreaM2, product min), so a
// smaller posted value cannot undercut the catalog minimum).
// Dimensions are centimetres.
type SizedLineInput struct {
	Label           string
	Qty             int
	Mode            string // unit | area | linear ("" = unit)
	LengthCm        float64
	WidthCm         float64
	UnitPrice       money.Piaster
	MinAreaM2       float64
	ProductSource   string
	ProductPublicID string
}

// pricedSizedLine is a validated line ready to store: qty=1 storage
// convention is the caller's choice (invoice), quotation lines keep
// the real qty with unit_price = resolved rate and line_total exact.
type pricedSizedLine struct {
	label       string
	qty         int
	unitPrice   money.Piaster
	total       money.Piaster
	pricingJSON string
}

// computeSizedLine validates and prices one line server-side at
// level. branchID scopes POS products (0 = any, quotation/invoice
// callers pass their branch).
func (s *Store) computeSizedLine(ctx context.Context, in SizedLineInput, level string, branchID int64) (pricedSizedLine, error) {
	label := strings.TrimSpace(in.Label)
	mode := in.Mode
	if mode == "" {
		mode = SizedModeUnit
	}
	if in.Qty <= 0 || in.Qty > 10_000_000 {
		return pricedSizedLine{}, validationErrorf("الكمية لازم تكون رقم أكبر من صفر")
	}
	unitPrice := in.UnitPrice
	minArea := in.MinAreaM2
	productName := ""
	if strings.TrimSpace(in.ProductPublicID) != "" {
		resolved, err := s.ResolveCatalogPrice(ctx, in.ProductSource, in.ProductPublicID, level, branchID)
		if err != nil {
			return pricedSizedLine{}, err
		}
		if resolved.Kind != mode {
			return pricedSizedLine{}, validationErrorf("المنتج المختار مش بيتسعر بالطريقة دي — غيّر طريقة التسعير أو المنتج")
		}
		unitPrice = resolved.Price
		productName = resolved.Name
		minArea = math.Max(minArea, resolved.MinAreaM2)
		if label == "" {
			label = resolved.Name
		}
	}
	if label == "" {
		return pricedSizedLine{}, validationErrorf("اسم البند مطلوب")
	}
	if unitPrice < 0 {
		return pricedSizedLine{}, validationErrorf("سعر الوحدة ما ينفعش يكون بالسالب")
	}
	var total money.Piaster
	var err error
	switch mode {
	case SizedModeUnit:
		if unitPrice > 0 && int64(in.Qty) > math.MaxInt64/int64(unitPrice) {
			return pricedSizedLine{}, validationErrorf("إجمالي البند أكبر من الحد المسموح")
		}
		total = money.Piaster(int64(in.Qty) * int64(unitPrice))
	case SizedModeArea:
		total, err = pricing.AreaCost(in.LengthCm, in.WidthCm, unitPrice, in.Qty, minArea)
	case SizedModeLinear:
		total, err = pricing.LinearCost(in.LengthCm, unitPrice, in.Qty)
	default:
		return pricedSizedLine{}, validationErrorf("طريقة التسعير لازم تكون بالقطعة أو بالمساحة أو بالمتر الطولي")
	}
	if err != nil {
		return pricedSizedLine{}, validationErrorf("المقاس أو السعر مش صح — راجع الطول والعرض والسعر")
	}
	record := map[string]any{
		"tab": "sized", "mode": mode, "qty": in.Qty,
		"length_cm": in.LengthCm, "width_cm": in.WidthCm,
		"unit_price_piasters": int64(unitPrice), "min_area_m2": minArea,
		"price_level": level, "line_total_piasters": int64(total),
	}
	if productName != "" {
		record["product_source"] = in.ProductSource
		record["product_public_id"] = in.ProductPublicID
		record["product_name"] = productName
	}
	raw, err := json.Marshal(record)
	if err != nil {
		return pricedSizedLine{}, fmt.Errorf("marshal sized pricing record: %w", err)
	}
	return pricedSizedLine{label: label, qty: in.Qty, unitPrice: unitPrice, total: total, pricingJSON: string(raw)}, nil
}

// AddSizedLine adds one by-size line to a DRAFT invoice. The level
// comes from the invoice's linked customer (walk-in = retail); the
// line is stored qty=1 x exact total (Task 16 convention, real qty
// and dimensions in pricing_json) so TotalsFor VAT stays exact.
// Branch: the line inherits the invoice branch via AddLine, and a
// POS product from another branch is refused.
func (s *Store) AddSizedLine(ctx context.Context, invoiceID int64, in SizedLineInput) error {
	var customerID sql.NullInt64
	var branchID int64
	var status string
	err := s.db.QueryRowContext(ctx,
		`SELECT customer_id, branch_id, status FROM invoices WHERE id = ?`, invoiceID,
	).Scan(&customerID, &branchID, &status)
	if errors.Is(err, sql.ErrNoRows) {
		return ErrInvoiceNotFound
	}
	if err != nil {
		return fmt.Errorf("read invoice for sized line: %w", err)
	}
	if status != InvoiceStatusDraft {
		return validationErrorf("الفاتورة اتقفلت — ماينفعش تضيف بنود بعد القفل")
	}
	level := s.CustomerPriceLevel(ctx, customerID.Int64)
	priced, err := s.computeSizedLine(ctx, in, level, branchID)
	if err != nil {
		return err
	}
	return s.AddLine(ctx, invoiceID, LineInput{
		Label: priced.label, Qty: 1, UnitPrice: priced.total, PricingJSON: priced.pricingJSON,
	})
}

// levelArg binds an optional level price (nil = SQL NULL = retail fallback).
func levelArg(p *money.Piaster) any {
	if p == nil {
		return nil
	}
	return int64(*p)
}
