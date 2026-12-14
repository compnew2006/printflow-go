package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"unicode/utf8"

	"printflow-go/internal/money"
)

// Currency is one additional (non-base) currency the tenant trades
// in: code (USD), display symbol ($), and RateMicro — base units
// per foreign unit x 1e6 (migration 052). The base currency itself
// lives in org_settings and is never a row here.
type Currency struct {
	Code      string
	Symbol    string
	RateMicro int64
}

// ListCurrencies returns the tenant's additional currencies by code.
func (s *Store) ListCurrencies(ctx context.Context) ([]Currency, error) {
	rows, err := s.db.QueryContext(ctx,
		`SELECT code, symbol, rate_micro FROM currencies ORDER BY code`)
	if err != nil {
		return nil, fmt.Errorf("list currencies: %w", err)
	}
	defer rows.Close()
	var out []Currency
	for rows.Next() {
		var c Currency
		if err := rows.Scan(&c.Code, &c.Symbol, &c.RateMicro); err != nil {
			return nil, fmt.Errorf("scan currency: %w", err)
		}
		out = append(out, c)
	}
	return out, rows.Err()
}

// CurrencyByCode returns one additional currency, or
// ErrCurrencyNotFound.
var ErrCurrencyNotFound = errors.New("العملة دي مش متسجلة — ضيفها من إعدادات المنظمة الأول")

func (s *Store) CurrencyByCode(ctx context.Context, code string) (Currency, error) {
	var c Currency
	err := s.db.QueryRowContext(ctx,
		`SELECT code, symbol, rate_micro FROM currencies WHERE code = ?`, code,
	).Scan(&c.Code, &c.Symbol, &c.RateMicro)
	if errors.Is(err, sql.ErrNoRows) {
		return Currency{}, ErrCurrencyNotFound
	}
	if err != nil {
		return Currency{}, fmt.Errorf("currency by code: %w", err)
	}
	return c, nil
}

// UpsertCurrency creates or updates an additional currency. The base
// currency code is refused (it is not foreign; its rate is 1 by
// definition and lives in org settings).
func (s *Store) UpsertCurrency(ctx context.Context, c Currency, actorID int64) error {
	c.Code = strings.ToUpper(strings.TrimSpace(c.Code))
	c.Symbol = strings.TrimSpace(c.Symbol)
	if len(c.Code) < 3 || len(c.Code) > 5 {
		return validationErrorf("كود العملة لازم يكون 3 حروف زي USD أو SAR")
	}
	for _, r := range c.Code {
		if r < 'A' || r > 'Z' {
			return validationErrorf("كود العملة لازم يكون حروف إنجليزية زي USD أو SAR")
		}
	}
	if c.Symbol == "" || utf8.RuneCountInString(c.Symbol) > 10 {
		return validationErrorf("رمز العملة مطلوب وقصير — زي $ أو ريال")
	}
	// Rate cap: 1000 base units per foreign unit covers every real
	// pair against EGP/SAR/USD and keeps SQL conversion exact.
	if c.RateMicro <= 0 || c.RateMicro > 1000*money.RateMicroUnit {
		return validationErrorf("سعر الصرف لازم يكون أكبر من صفر — وحدة واحدة من العملة تساوي كام من العملة الأساسية؟")
	}
	org, err := s.OrgSettings(ctx)
	if err != nil {
		return err
	}
	if c.Code == org.BaseCurrency {
		return validationErrorf("دي العملة الأساسية نفسها — سعرها واحد بالتعريف ومش بتتضاف كعملة إضافية")
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("begin upsert currency: %w", err)
	}
	defer tx.Rollback()
	if _, err := tx.ExecContext(ctx,
		`INSERT INTO currencies (code, symbol, rate_micro) VALUES (?, ?, ?)
		 ON CONFLICT(code) DO UPDATE SET symbol = excluded.symbol,
		   rate_micro = excluded.rate_micro,
		   updated_at = strftime('%Y-%m-%dT%H:%M:%fZ', 'now')`,
		c.Code, c.Symbol, c.RateMicro,
	); err != nil {
		return fmt.Errorf("upsert currency: %w", err)
	}
	if err := s.LogTx(ctx, tx, actorID, "currency.upsert", "currencies", c.Code, 1); err != nil {
		return err
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("commit currency: %w", err)
	}
	return nil
}

// SetInvoiceCurrency chooses a draft invoice's currency ("" or the
// base code = base currency) and snapshots the current exchange
// rate onto the invoice. Locked at finalise like lines/discount/
// customer: an issued invoice's base value never moves. A POS
// shift's cart draft is refused outright: POS prices, tendered
// cash, pos_sales and shift reconciliation are all base currency,
// so a foreign cart would book foreign minor units as base.
func (s *Store) SetInvoiceCurrency(ctx context.Context, invoiceID int64, code string, actorID int64) error {
	code = strings.ToUpper(strings.TrimSpace(code))
	org, err := s.OrgSettings(ctx)
	if err != nil {
		return err
	}
	rate := int64(money.RateMicroUnit)
	if code == org.BaseCurrency {
		code = ""
	}
	if code != "" {
		cur, err := s.CurrencyByCode(ctx, code)
		if err != nil {
			return err
		}
		rate = cur.RateMicro
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("begin set invoice currency: %w", err)
	}
	defer tx.Rollback()
	if err := guardStorefrontInvoice(ctx, tx, invoiceID); err != nil {
		return err
	}
	var publicID, status string
	var branchID int64
	err = tx.QueryRowContext(ctx,
		"SELECT public_id, status, branch_id FROM invoices WHERE id = ?", invoiceID,
	).Scan(&publicID, &status, &branchID)
	if errors.Is(err, sql.ErrNoRows) {
		return ErrInvoiceNotFound
	}
	if err != nil {
		return fmt.Errorf("read invoice %d: %w", invoiceID, err)
	}
	if status != InvoiceStatusDraft {
		return validationErrorf("الفاتورة اتقفلت — ماينفعش تغير عملتها بعد القفل")
	}
	var posCarts int
	if err := tx.QueryRowContext(ctx,
		`SELECT COUNT(*) FROM pos_shifts WHERE draft_invoice_id = ?`, invoiceID,
	).Scan(&posCarts); err != nil {
		return fmt.Errorf("check pos cart invoice: %w", err)
	}
	if posCarts > 0 {
		return validationErrorf("دي سلة نقطة بيع — عملتها هي العملة الأساسية وماينفعش تتغير من هنا")
	}
	res, err := tx.ExecContext(ctx,
		"UPDATE invoices SET currency_code = ?, exchange_rate_micro = ? WHERE id = ? AND status = ?",
		code, rate, invoiceID, InvoiceStatusDraft)
	if err != nil {
		return fmt.Errorf("set invoice currency: %w", err)
	}
	if affected, err := res.RowsAffected(); err != nil || affected == 0 {
		if err != nil {
			return fmt.Errorf("invoice currency rows affected: %w", err)
		}
		return validationErrorf("الفاتورة اتقفلت — ماينفعش تغير عملتها بعد القفل")
	}
	if err := s.logCreateTx(ctx, tx, actorID, "invoice.currency", "invoice", publicID, branchID); err != nil {
		return err
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("commit invoice currency: %w", err)
	}
	return nil
}
