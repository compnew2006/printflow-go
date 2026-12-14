package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"

	"printflow-go/internal/money"
	"printflow-go/internal/pricing"
)

// Paper is one catalog paper identity: a kind at a weight and sheet
// size, priced per sheet in piasters. StockSheets is a display total
// only (MT7 delta) — the real per-branch balance lives in branch_stock
// and is the only thing deduction/transfer ever touches.
type Paper struct {
	ID            int64
	PublicID      string
	Kind          string
	GSM           int
	WidthMM       int
	HeightMM      int
	PricePerSheet money.Piaster
	// Optional per-level prices (migration 044); nil = retail fallback.
	PriceTrade     *money.Piaster
	PriceWholesale *money.Piaster
	StockSheets    int
	// Unit is the counting unit of branch_stock.qty (migration
	// 053): sheet (default), ream, pack, roll, kg, meter,
	// square_meter, piece or liter.
	Unit string
	// MinStock is the low-stock threshold in Unit; 0 = none set.
	MinStock int
}

// ErrPaperDuplicate marks an AddPaper refused because the same
// (kind, gsm, width, height) identity already exists in the catalog
// (audit B5). Handlers classify it with errors.Is and show the Arabic
// «موجود أصلًا» message instead of substring-matching SQLite text.
var ErrPaperDuplicate = errors.New("paper already exists in catalog")

// AddPaper inserts one catalog paper. A duplicate (kind, gsm, width,
// height) is rejected by the table's UNIQUE constraint and returned as
// ErrPaperDuplicate (audit B5: دوبلكس 350g must not exist at two
// prices). Field validation mirrors the table CHECKs so callers get a
// user-facing Arabic ValidationError, never a raw constraint failure.
// StockSheets lands in the display total only; the catalog UI uses
// AddPaperWithBranchStock so entered stock is real branch balance.
func (s *Store) AddPaper(ctx context.Context, p Paper) error {
	return s.addPaper(ctx, p, 0)
}

// AddPaperWithBranchStock is AddPaper plus seeding the creator's
// branch balance (branch_stock) with p.StockSheets in the same
// transaction — the balance BOM deduction and low-stock alerts read,
// so stock typed into the add form is not a display-only number.
func (s *Store) AddPaperWithBranchStock(ctx context.Context, p Paper, branchID int64) error {
	return s.addPaper(ctx, p, branchID)
}

func (s *Store) addPaper(ctx context.Context, p Paper, branchID int64) error {
	p.Kind = strings.TrimSpace(p.Kind)
	if p.Kind == "" {
		return validationErrorf("نوع الورق مطلوب")
	}
	if p.GSM <= 0 || p.WidthMM <= 0 || p.HeightMM <= 0 {
		return validationErrorf("الجرام ومقاس الفرخ لازم يكونوا أكبر من صفر")
	}
	if p.PricePerSheet < 0 || p.StockSheets < 0 || p.MinStock < 0 {
		return validationErrorf("سعر الفرخ والمخزون ما ينفعش يكونوا بالسالب")
	}
	unit, err := normalizeUnit(p.Unit)
	if err != nil {
		return err
	}
	p.Unit = unit
	publicID, err := newPublicID()
	if err != nil {
		return fmt.Errorf("generate paper public id: %w", err)
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("begin add paper: %w", err)
	}
	defer tx.Rollback()
	res, err := tx.ExecContext(ctx,
		`INSERT INTO papers (public_id, kind, gsm, width_mm, height_mm, price_per_sheet, stock_sheets, price_trade, price_wholesale, unit, min_stock)
		 VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		publicID, p.Kind, p.GSM, p.WidthMM, p.HeightMM, int64(p.PricePerSheet), p.StockSheets,
		levelArg(p.PriceTrade), levelArg(p.PriceWholesale), p.Unit, p.MinStock,
	)
	if err != nil {
		if strings.Contains(err.Error(), "UNIQUE constraint failed: papers.") {
			return fmt.Errorf("%w: %s %d جرام %d×%d مم", ErrPaperDuplicate, p.Kind, p.GSM, p.WidthMM, p.HeightMM)
		}
		return fmt.Errorf("insert paper: %w", err)
	}
	if branchID > 0 && p.StockSheets > 0 {
		paperID, err := res.LastInsertId()
		if err != nil {
			return fmt.Errorf("add paper id: %w", err)
		}
		// Opening balance through the ledger (053): branch_stock,
		// display total and the 'opening' movement commit together.
		if err := ledgerStockTx(ctx, tx, paperID, branchID, StockOpening, p.StockSheets, "رصيد افتتاحي عند إضافة الصنف", 0); err != nil {
			return err
		}
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("commit add paper: %w", err)
	}
	return nil
}

// UpdatePaper edits one catalog paper's price per sheet and stock,
// addressed by public_id (the catalog page's edit form). Identity
// fields (kind/gsm/size) are not editable here: changing them would
// silently re-identify a paper that lines/BOM already reference — a
// different paper is a new catalog row. With branchID > 0, stock is
// that branch's real balance (branch_stock upsert) and the display
// total papers.stock_sheets is recomputed as the sum of all branch
// balances in the same transaction, so the total can never drift
// from the balances deduction reads; branchID <= 0 sets the total
// only (legacy callers/tests). An unknown public_id returns
// sql.ErrNoRows and changes nothing.
func (s *Store) UpdatePaper(ctx context.Context, publicID string, pricePerSheet money.Piaster, stockSheets int, branchID int64) error {
	if pricePerSheet < 0 || stockSheets < 0 {
		return validationErrorf("سعر الفرخ والمخزون ما ينفعش يكونوا بالسالب")
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("begin update paper: %w", err)
	}
	defer tx.Rollback()
	var paperID int64
	err = tx.QueryRowContext(ctx,
		`SELECT id FROM papers WHERE public_id = ?`, publicID,
	).Scan(&paperID)
	if errors.Is(err, sql.ErrNoRows) {
		return sql.ErrNoRows
	}
	if err != nil {
		return fmt.Errorf("update paper lookup: %w", err)
	}
	if branchID > 0 {
		// Setting the branch balance is an adjustment of
		// (new - current); ledger it (053) so the edit is never an
		// unexplained balance change. No delta = no ledger row.
		var current int
		if err := tx.QueryRowContext(ctx,
			`SELECT COALESCE((SELECT qty FROM branch_stock WHERE paper_id = ? AND branch_id = ?), 0)`,
			paperID, branchID).Scan(&current); err != nil {
			return fmt.Errorf("read current branch stock: %w", err)
		}
		if delta := stockSheets - current; delta != 0 {
			if err := ledgerStockTx(ctx, tx, paperID, branchID, StockAdjustment, delta, "تعديل مخزون من الكتالوج", 0); err != nil {
				return err
			}
		}
		if _, err := tx.ExecContext(ctx,
			`UPDATE papers SET price_per_sheet = ?,
			 stock_sheets = COALESCE((SELECT SUM(qty) FROM branch_stock WHERE paper_id = ?), 0)
			 WHERE id = ?`,
			int64(pricePerSheet), paperID, paperID,
		); err != nil {
			return fmt.Errorf("update paper: %w", err)
		}
	} else if _, err := tx.ExecContext(ctx,
		`UPDATE papers SET price_per_sheet = ?, stock_sheets = ? WHERE id = ?`,
		int64(pricePerSheet), stockSheets, paperID,
	); err != nil {
		return fmt.Errorf("update paper: %w", err)
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("commit update paper: %w", err)
	}
	return nil
}

// ListPapers returns the tenant's whole paper catalog in id order.
func (s *Store) ListPapers(ctx context.Context) ([]Paper, error) {
	rows, err := s.db.QueryContext(ctx,
		`SELECT id, public_id, kind, gsm, width_mm, height_mm, price_per_sheet, stock_sheets, price_trade, price_wholesale, unit, min_stock
		 FROM papers ORDER BY id`,
	)
	if err != nil {
		return nil, fmt.Errorf("list papers: %w", err)
	}
	defer rows.Close()
	var papers []Paper
	for rows.Next() {
		var p Paper
		var price int64
		var trade, wholesale sql.NullInt64
		if err := rows.Scan(&p.ID, &p.PublicID, &p.Kind, &p.GSM, &p.WidthMM, &p.HeightMM, &price, &p.StockSheets, &trade, &wholesale, &p.Unit, &p.MinStock); err != nil {
			return nil, fmt.Errorf("scan paper: %w", err)
		}
		p.PricePerSheet = money.Piaster(price)
		p.PriceTrade, p.PriceWholesale = levelPtr(trade), levelPtr(wholesale)
		papers = append(papers, p)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("list papers: %w", err)
	}
	return papers, nil
}

// TransferStock moves qty sheets of paperID from one branch to another
// in ONE transaction: a guarded debit (UPDATE ... WHERE qty >= ?) so an
// insufficient source balance refuses atomically — neither balance
// changes — then an upsert credit on the target row. papers.stock_sheets
// is a display total and is deliberately not touched: a transfer does
// not change the tenant total.
func (s *Store) TransferStock(ctx context.Context, paperID, fromBranchID, toBranchID int64, qty int) error {
	if qty <= 0 {
		return validationErrorf("كمية التحويل يجب أن تكون أكبر من صفر")
	}
	if fromBranchID == toBranchID {
		return validationErrorf("لا يمكن التحويل لنفس الفرع")
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("begin transfer stock: %w", err)
	}
	defer tx.Rollback()

	res, err := tx.ExecContext(ctx,
		`UPDATE branch_stock SET qty = qty - ?
		 WHERE paper_id = ? AND branch_id = ? AND qty >= ?`,
		qty, paperID, fromBranchID, qty,
	)
	if err != nil {
		return fmt.Errorf("debit branch stock: %w", err)
	}
	affected, err := res.RowsAffected()
	if err != nil {
		return fmt.Errorf("debit branch stock rows affected: %w", err)
	}
	if affected == 0 {
		return validationErrorf("رصيد الفرع المصدر غير كافٍ لتحويل %s", pricing.ArabicCountLabel(qty, "ورقة", "ورقتان", "ورقات"))
	}
	// Paired ledger rows (053) in the same transaction: the debit
	// above is transfer_out, the credit below is transfer_in.
	var fromBalance int
	if err := tx.QueryRowContext(ctx,
		`SELECT qty FROM branch_stock WHERE paper_id = ? AND branch_id = ?`,
		paperID, fromBranchID).Scan(&fromBalance); err != nil {
		return fmt.Errorf("read source stock balance: %w", err)
	}
	if err := insertStockLedgerTx(ctx, tx, &StockMovement{
		PaperID: paperID, BranchID: fromBranchID, Kind: StockTransferOut,
		Delta: -qty, BalanceAfter: fromBalance, Reason: "تحويل بين الفروع",
	}); err != nil {
		return err
	}
	if err := ledgerStockTx(ctx, tx, paperID, toBranchID, StockTransferIn, qty, "تحويل بين الفروع", 0); err != nil {
		return err
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("commit transfer stock: %w", err)
	}
	return nil
}

// SetPaperUnitMinStock edits a paper's counting unit and low-stock
// threshold by public_id (the catalog edit form). Identity and
// balances are untouched; an unknown public_id is sql.ErrNoRows.
func (s *Store) SetPaperUnitMinStock(ctx context.Context, publicID, unit string, minStock int) error {
	normalized, err := normalizeUnit(unit)
	if err != nil {
		return err
	}
	if minStock < 0 {
		return validationErrorf("حد التنبيه للمخزون ما ينفعش يكون بالسالب")
	}
	res, err := s.db.ExecContext(ctx,
		`UPDATE papers SET unit = ?, min_stock = ? WHERE public_id = ?`,
		normalized, minStock, publicID)
	if err != nil {
		return fmt.Errorf("update paper unit/min_stock: %w", err)
	}
	affected, err := res.RowsAffected()
	if err != nil {
		return fmt.Errorf("update paper unit rows: %w", err)
	}
	if affected == 0 {
		return sql.ErrNoRows
	}
	return nil
}
