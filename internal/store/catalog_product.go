package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"

	"printflow-go/internal/money"
)

// Catalog product tabs (EgyPrint gap audit 2026-12-14: «product form
// tabs + ready sizes + availability toggle»).
//
// REUSE, no parallel product system: the catalog product IS the
// pos_products row (the same row the POS grid sells and BOM lines
// attach to). Details/prices edit that row, the BOM tab reads the
// existing product_bom_lines, and availability is the existing
// pos_products.active flag — ListPOSProducts and ResolveCatalogPrice
// already refuse inactive products, so toggling it off removes the
// product from the POS grid and from any new priced line; the shop
// list below reads the same flag. Ready sizes are the one new table
// (migration 053): preset dimensions with an optional price
// override, computed from the product price when no override is set.

const catalogProductCols = `id, public_id, name, kind, price, price_trade, price_wholesale, min_area_x10000, branch_id, active`

func scanCatalogProduct(row interface{ Scan(...any) error }) (POSProduct, error) {
	var p POSProduct
	var price, minArea int64
	var trade, wholesale sql.NullInt64
	var active int
	if err := row.Scan(&p.ID, &p.PublicID, &p.Name, &p.Kind, &price, &trade, &wholesale, &minArea, &p.BranchID, &active); err != nil {
		return POSProduct{}, err
	}
	p.Price = money.Piaster(price)
	p.PriceTrade, p.PriceWholesale = levelPtr(trade), levelPtr(wholesale)
	p.MinAreaM2 = float64(minArea) / 10_000
	p.Active = active == 1
	p.Source = POSSourceProduct
	return p, nil
}

// ListCatalogProducts returns every POS product in scope, inactive
// included (the catalog must list an unavailable product so it can
// be edited and turned back on — the POS grid is the surface that
// hides it, via ListPOSProducts).
func (s *Store) ListCatalogProducts(ctx context.Context, sc BranchScope) ([]POSProduct, error) {
	query := `SELECT ` + catalogProductCols + ` FROM pos_products`
	var args []any
	if clause, cargs := BranchScopeClause(sc); clause != "" {
		query += " WHERE " + clause
		args = append(args, cargs...)
	}
	rows, err := s.db.QueryContext(ctx, query+" ORDER BY name, id", args...)
	if err != nil {
		return nil, fmt.Errorf("list catalog products: %w", err)
	}
	defer rows.Close()
	var out []POSProduct
	for rows.Next() {
		p, err := scanCatalogProduct(rows)
		if err != nil {
			return nil, fmt.Errorf("scan catalog product: %w", err)
		}
		out = append(out, p)
	}
	return out, rows.Err()
}

// GetCatalogProduct reads one product by public id, inactive
// included. Unknown and out-of-branch-scope read alike
// (ErrPOSNotFound), the POS precedent.
func (s *Store) GetCatalogProduct(ctx context.Context, publicID string, sc BranchScope) (POSProduct, error) {
	p, err := scanCatalogProduct(s.db.QueryRowContext(ctx,
		`SELECT `+catalogProductCols+` FROM pos_products WHERE public_id = ?`,
		strings.TrimSpace(publicID)))
	if errors.Is(err, sql.ErrNoRows) || (err == nil && !sc.CrossBranch && p.BranchID != sc.BranchID) {
		return POSProduct{}, ErrPOSNotFound
	}
	if err != nil {
		return POSProduct{}, fmt.Errorf("catalog product lookup: %w", err)
	}
	return p, nil
}

// UpdatePOSProduct edits a product's details/prices in place (the
// catalog details + prices tabs). Branch and availability are not
// editable here: branch moves would orphan BOM/stock scope, and
// availability has its own toggle (SetPOSProductActive). A duplicate
// name in the branch is the same friendly validation as create.
func (s *Store) UpdatePOSProduct(ctx context.Context, publicID string, p POSProduct, sc BranchScope, actorID int64) (POSProduct, error) {
	if err := validatePOSProduct(&p); err != nil {
		return POSProduct{}, err
	}
	current, err := s.GetCatalogProduct(ctx, publicID, sc)
	if err != nil {
		return POSProduct{}, err
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return POSProduct{}, fmt.Errorf("begin update pos product: %w", err)
	}
	defer tx.Rollback()
	if _, err := tx.ExecContext(ctx,
		`UPDATE pos_products SET name = ?, kind = ?, price = ?, price_trade = ?, price_wholesale = ?, min_area_x10000 = ?
		 WHERE id = ?`,
		p.Name, p.Kind, int64(p.Price), levelArg(p.PriceTrade), levelArg(p.PriceWholesale),
		int64(p.MinAreaM2*10_000+0.5), current.ID); err != nil {
		return POSProduct{}, posUniqueOrWrap(err, "منتج بنفس الاسم موجود في الفرع ده", "update pos product")
	}
	if err := s.logCreateTx(ctx, tx, actorID, "pos.product.update", "pos_product", current.PublicID, current.BranchID); err != nil {
		return POSProduct{}, err
	}
	if err := tx.Commit(); err != nil {
		return POSProduct{}, fmt.Errorf("commit update pos product: %w", err)
	}
	return s.GetCatalogProduct(ctx, publicID, sc)
}

// SetPOSProductActive is the availability toggle: active=false takes
// the product out of the POS grid, price resolution and the shop
// list (all read pos_products.active); the row, its BOM and its
// ready sizes stay, so turning it back on restores everything.
func (s *Store) SetPOSProductActive(ctx context.Context, publicID string, active bool, sc BranchScope, actorID int64) error {
	current, err := s.GetCatalogProduct(ctx, publicID, sc)
	if err != nil {
		return err
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("begin set product active: %w", err)
	}
	defer tx.Rollback()
	activeInt, action := 0, "pos.product.disable"
	if active {
		activeInt, action = 1, "pos.product.enable"
	}
	if _, err := tx.ExecContext(ctx,
		`UPDATE pos_products SET active = ? WHERE id = ?`, activeInt, current.ID); err != nil {
		return fmt.Errorf("set product active: %w", err)
	}
	if err := s.logCreateTx(ctx, tx, actorID, action, "pos_product", current.PublicID, current.BranchID); err != nil {
		return err
	}
	return tx.Commit()
}

// ReadySize is one preset dimension of a catalog product. Price is
// an optional override in piasters; nil = computed from the product
// (see EffectivePrice).
type ReadySize struct {
	ID              int64
	PublicID        string
	ProductID       int64
	ProductPublicID string
	Label           string
	WidthMM         int
	HeightMM        int
	Price           *money.Piaster
	// Optional per-level overrides (the variant price levels);
	// nil falls back to Price, then to the computed product price.
	PriceTrade     *money.Piaster
	PriceWholesale *money.Piaster
	SortOrder      int
	Active         bool
	BranchID       int64
}

// EffectivePrice is the ready size's selling price for product p:
// the override when set, else area = price/m² x size, linear =
// price/m x width, unit = the unit price. Integer piasters, rounded
// half-up — the same exact-money rule as every other price.
func (r ReadySize) EffectivePrice(p POSProduct) money.Piaster {
	return r.EffectivePriceLevel(p, PriceLevelRetail)
}

// EffectivePriceLevel is EffectivePrice at a customer price level:
// a level override wins, then the retail override, then the
// computed price from the product's own level price.
func (r ReadySize) EffectivePriceLevel(p POSProduct, level string) money.Piaster {
	if level == PriceLevelTrade && r.PriceTrade != nil {
		return *r.PriceTrade
	}
	if level == PriceLevelWholesale && r.PriceWholesale != nil {
		return *r.PriceWholesale
	}
	if r.Price != nil {
		return *r.Price
	}
	p.Price = ResolveLevelPrice(p.Price, p.PriceTrade, p.PriceWholesale, level)
	switch p.Kind {
	case POSProductArea:
		// price x (Wmm x Hmm / 1e6 mm²-per-m²), half-up.
		return money.Piaster((int64(p.Price)*int64(r.WidthMM)*int64(r.HeightMM) + 500_000) / 1_000_000)
	case POSProductLinear:
		return money.Piaster((int64(p.Price)*int64(r.WidthMM) + 500) / 1000)
	default:
		return p.Price
	}
}

// CreateReadySize adds a preset size to a product in scope. The
// label is unique per product («A5» once); dimensions must be
// positive and sane (<= 100m a side — a typo guard, not a product
// limit), an override price cannot be negative.
func (s *Store) CreateReadySize(ctx context.Context, productPublicID string, in ReadySize, sc BranchScope, actorID int64) (ReadySize, error) {
	in.Label = strings.TrimSpace(in.Label)
	if in.Label == "" {
		return ReadySize{}, validationErrorf("اسم المقاس الجاهز مطلوب")
	}
	if in.WidthMM <= 0 || in.HeightMM <= 0 || in.WidthMM > 100_000 || in.HeightMM > 100_000 {
		return ReadySize{}, validationErrorf("مقاس العرض والطول لازم يكونوا أكبر من صفر")
	}
	for _, lp := range []*money.Piaster{in.Price, in.PriceTrade, in.PriceWholesale} {
		if lp != nil && *lp < 0 {
			return ReadySize{}, validationErrorf("سعر المقاس ما ينفعش يكون بالسالب")
		}
	}
	product, err := s.GetCatalogProduct(ctx, productPublicID, sc)
	if err != nil {
		return ReadySize{}, err
	}
	publicID, err := newPublicID()
	if err != nil {
		return ReadySize{}, fmt.Errorf("generate ready size public id: %w", err)
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return ReadySize{}, fmt.Errorf("begin create ready size: %w", err)
	}
	defer tx.Rollback()
	res, err := tx.ExecContext(ctx,
		`INSERT INTO product_ready_sizes (public_id, product_id, label, width_mm, height_mm, price, price_trade, price_wholesale, sort_order, branch_id)
		 VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		publicID, product.ID, in.Label, in.WidthMM, in.HeightMM, levelArg(in.Price),
		levelArg(in.PriceTrade), levelArg(in.PriceWholesale), in.SortOrder, product.BranchID)
	if err != nil {
		return ReadySize{}, posUniqueOrWrap(err, "مقاس جاهز بنفس الاسم موجود للمنتج ده", "insert ready size")
	}
	id, _ := res.LastInsertId()
	if err := s.logCreateTx(ctx, tx, actorID, "pos.product.size.create", "product_ready_size", publicID, product.BranchID); err != nil {
		return ReadySize{}, err
	}
	if err := tx.Commit(); err != nil {
		return ReadySize{}, fmt.Errorf("commit create ready size: %w", err)
	}
	in.ID, in.PublicID = id, publicID
	in.ProductID, in.ProductPublicID, in.BranchID = product.ID, product.PublicID, product.BranchID
	in.Active = true
	return in, nil
}

// ListReadySizes returns a product's ready sizes in creation order.
// The product must be visible under sc (foreign = ErrPOSNotFound).
func (s *Store) ListReadySizes(ctx context.Context, productPublicID string, sc BranchScope) ([]ReadySize, error) {
	product, err := s.GetCatalogProduct(ctx, productPublicID, sc)
	if err != nil {
		return nil, err
	}
	rows, err := s.db.QueryContext(ctx,
		`SELECT id, public_id, label, width_mm, height_mm, price, price_trade, price_wholesale, sort_order, active, branch_id
		 FROM product_ready_sizes WHERE product_id = ? ORDER BY sort_order, id`, product.ID)
	if err != nil {
		return nil, fmt.Errorf("list ready sizes: %w", err)
	}
	defer rows.Close()
	var out []ReadySize
	for rows.Next() {
		var r ReadySize
		var price, trade, wholesale sql.NullInt64
		var active int
		if err := rows.Scan(&r.ID, &r.PublicID, &r.Label, &r.WidthMM, &r.HeightMM, &price, &trade, &wholesale, &r.SortOrder, &active, &r.BranchID); err != nil {
			return nil, fmt.Errorf("scan ready size: %w", err)
		}
		r.ProductID, r.ProductPublicID = product.ID, product.PublicID
		r.Price = levelPtr(price)
		r.PriceTrade, r.PriceWholesale = levelPtr(trade), levelPtr(wholesale)
		r.Active = active == 1
		out = append(out, r)
	}
	return out, rows.Err()
}

// SetReadySizeActive toggles one ready size's own availability: an
// inactive size stays in the catalog tab but leaves the shop list.
func (s *Store) SetReadySizeActive(ctx context.Context, sizePublicID string, active bool, sc BranchScope, actorID int64) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("begin set ready size active: %w", err)
	}
	defer tx.Rollback()
	var id, branchID int64
	err = tx.QueryRowContext(ctx,
		`SELECT id, branch_id FROM product_ready_sizes WHERE public_id = ?`,
		strings.TrimSpace(sizePublicID)).Scan(&id, &branchID)
	if errors.Is(err, sql.ErrNoRows) || (err == nil && !sc.CrossBranch && branchID != sc.BranchID) {
		return ErrPOSNotFound
	}
	if err != nil {
		return fmt.Errorf("ready size lookup: %w", err)
	}
	activeInt, action := 0, "pos.product.size.disable"
	if active {
		activeInt, action = 1, "pos.product.size.enable"
	}
	if _, err := tx.ExecContext(ctx,
		`UPDATE product_ready_sizes SET active = ? WHERE id = ?`, activeInt, id); err != nil {
		return fmt.Errorf("set ready size active: %w", err)
	}
	if err := s.logCreateTx(ctx, tx, actorID, action, "product_ready_size", strings.TrimSpace(sizePublicID), branchID); err != nil {
		return err
	}
	return tx.Commit()
}

// DeleteReadySize removes one ready size in scope.
func (s *Store) DeleteReadySize(ctx context.Context, sizePublicID string, sc BranchScope, actorID int64) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("begin delete ready size: %w", err)
	}
	defer tx.Rollback()
	var id, branchID int64
	err = tx.QueryRowContext(ctx,
		`SELECT id, branch_id FROM product_ready_sizes WHERE public_id = ?`,
		strings.TrimSpace(sizePublicID)).Scan(&id, &branchID)
	if errors.Is(err, sql.ErrNoRows) || (err == nil && !sc.CrossBranch && branchID != sc.BranchID) {
		return ErrPOSNotFound
	}
	if err != nil {
		return fmt.Errorf("ready size lookup: %w", err)
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM product_ready_sizes WHERE id = ?`, id); err != nil {
		return fmt.Errorf("delete ready size: %w", err)
	}
	if err := s.logCreateTx(ctx, tx, actorID, "pos.product.size.delete", "product_ready_size", strings.TrimSpace(sizePublicID), branchID); err != nil {
		return err
	}
	return tx.Commit()
}

// ShopProduct is one available product on the public storefront,
// with its ready sizes. Availability is pos_products.active: an
// unavailable product never reaches the shop.
type ShopProduct struct {
	Product POSProduct
	Sizes   []ReadySize
}

// ListShopProducts returns every available (active) product across
// branches for the public shop, ready sizes attached. Branch is on
// the product row; the shop form already lets the customer pick a
// pickup branch.
func (s *Store) ListShopProducts(ctx context.Context) ([]ShopProduct, error) {
	products, err := s.ListCatalogProducts(ctx, BranchScope{CrossBranch: true})
	if err != nil {
		return nil, err
	}
	var out []ShopProduct
	for _, p := range products {
		if !p.Active {
			continue
		}
		sizes, err := s.ListReadySizes(ctx, p.PublicID, BranchScope{CrossBranch: true})
		if err != nil {
			return nil, err
		}
		var activeSizes []ReadySize
		for _, size := range sizes {
			if size.Active {
				activeSizes = append(activeSizes, size)
			}
		}
		out = append(out, ShopProduct{Product: p, Sizes: activeSizes})
	}
	return out, nil
}
