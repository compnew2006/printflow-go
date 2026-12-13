package store

import (
	"context"
	"database/sql"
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
}

// AddPaper inserts one catalog paper. A duplicate (kind, gsm, width,
// height) is rejected by the table's UNIQUE constraint and the error is
// returned wrapped (audit B5: دوبلكس 350g must not exist at two prices).
func (s *Store) AddPaper(ctx context.Context, p Paper) error {
	p.Kind = strings.TrimSpace(p.Kind)
	if p.Kind == "" {
		return fmt.Errorf("نوع الورق مطلوب")
	}
	publicID, err := newPublicID()
	if err != nil {
		return fmt.Errorf("generate paper public id: %w", err)
	}
	if _, err := s.db.ExecContext(ctx,
		`INSERT INTO papers (public_id, kind, gsm, width_mm, height_mm, price_per_sheet, stock_sheets, price_trade, price_wholesale)
		 VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		publicID, p.Kind, p.GSM, p.WidthMM, p.HeightMM, int64(p.PricePerSheet), p.StockSheets,
		levelArg(p.PriceTrade), levelArg(p.PriceWholesale),
	); err != nil {
		return fmt.Errorf("insert paper: %w", err)
	}
	return nil
}

// ListPapers returns the tenant's whole paper catalog in id order.
func (s *Store) ListPapers(ctx context.Context) ([]Paper, error) {
	rows, err := s.db.QueryContext(ctx,
		`SELECT id, public_id, kind, gsm, width_mm, height_mm, price_per_sheet, stock_sheets, price_trade, price_wholesale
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
		if err := rows.Scan(&p.ID, &p.PublicID, &p.Kind, &p.GSM, &p.WidthMM, &p.HeightMM, &price, &p.StockSheets, &trade, &wholesale); err != nil {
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
		return fmt.Errorf("كمية التحويل يجب أن تكون أكبر من صفر")
	}
	if fromBranchID == toBranchID {
		return fmt.Errorf("لا يمكن التحويل لنفس الفرع")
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
		return fmt.Errorf("رصيد الفرع المصدر غير كافٍ لتحويل %s", pricing.ArabicCountLabel(qty, "ورقة", "ورقتان", "ورقات"))
	}
	if _, err := tx.ExecContext(ctx,
		`INSERT INTO branch_stock (paper_id, branch_id, qty) VALUES (?, ?, ?)
		 ON CONFLICT (paper_id, branch_id) DO UPDATE SET qty = qty + excluded.qty`,
		paperID, toBranchID, qty,
	); err != nil {
		return fmt.Errorf("credit branch stock: %w", err)
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("commit transfer stock: %w", err)
	}
	return nil
}
