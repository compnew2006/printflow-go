package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"

	"printflow-go/internal/money"
)

// Supplier payments + adjustment notes (EgyPrint gap audit
// 2026-12-14, migration 053). suppliers.balance (positive = owed
// TO the supplier) only ever changes together with a
// supplier_transactions row in the same transaction, so the
// balance is always explainable. A payment may be paid from a
// treasury wallet: the guarded 'out' movement, the balance drop
// and the transaction row commit or roll back together (the
// AddExpense pattern). Overpaying is allowed — a negative balance
// is prepaid credit in the shop's favour (020 convention).

// Supplier transaction kinds.
const (
	SupplierPaymentKind = "payment"
	SupplierCreditNote  = "credit_note"
	SupplierDebitNote   = "debit_note"
)

// SupplierTransactionKindLabel renders a kind in Arabic.
func SupplierTransactionKindLabel(kind string) string {
	switch kind {
	case SupplierPaymentKind:
		return "دفعة للمورد"
	case SupplierCreditNote:
		return "إشعار دائن (خصم/مرتجع)"
	case SupplierDebitNote:
		return "إشعار مدين (إضافة)"
	default:
		return kind
	}
}

// SupplierTransaction is one balance-changing record.
type SupplierTransaction struct {
	ID           int64
	PublicID     string
	SupplierID   int64
	SupplierName string // filled by ListSupplierTransactions
	Kind         string
	Amount       money.Piaster // always positive
	BalanceDelta money.Piaster // signed effect on suppliers.balance
	Note         string
	// PaymentMethod (cash/card/bank_transfer) and Reference are
	// payment-only; NoteNumber is the generated CN-/DN- number of
	// an adjustment note.
	PaymentMethod string
	Reference     string
	NoteNumber    string
	WalletID      int64 // 0 = no wallet
	BranchID      int64
	CreatedBy     int64
	CreatedAt     string
}

// SupplierPayment is the PaySupplier input. WalletID 0 records the
// payment without a treasury movement (paid outside the wallets);
// BranchID is the recording branch (the wallet's branch when a
// wallet is chosen — the handler resolves scope, the store keeps
// the wallet's own branch on the movement).
type SupplierPayment struct {
	SupplierID    int64
	Amount        money.Piaster
	WalletID      int64
	Note          string
	PaymentMethod string // cash/card/bank_transfer, '' = unspecified
	Reference     string
	BranchID      int64
	CreatedBy     int64
}

// SupplierAdjustment is the AddSupplierAdjustment input: a credit
// or debit note. Note is required — an adjustment without a stated
// reason is not recorded.
type SupplierAdjustment struct {
	SupplierID int64
	Kind       string // SupplierCreditNote or SupplierDebitNote
	Amount     money.Piaster
	Note       string
	BranchID   int64
	CreatedBy  int64
}

// PaySupplier records a payment to a supplier: balance -= amount,
// one transaction row, and — with a wallet — one guarded 'out'
// movement that refuses (ErrInsufficientWalletBalance /
// ErrWalletNotFound) storing nothing when the wallet cannot cover
// it. Unknown supplier is ErrSupplierNotFound.
func (s *Store) PaySupplier(ctx context.Context, p SupplierPayment) (SupplierTransaction, error) {
	if p.Amount <= 0 {
		return SupplierTransaction{}, validationErrorf("مبلغ الدفعة لازم يكون أكبر من صفر")
	}
	if p.BranchID <= 0 {
		p.BranchID = 1
	}
	p.Note = strings.TrimSpace(p.Note)
	p.Reference = strings.TrimSpace(p.Reference)
	switch p.PaymentMethod {
	case "", "cash", "card", "bank_transfer":
	default:
		return SupplierTransaction{}, validationErrorf("طريقة الدفع لازم تكون نقدي أو بطاقة أو تحويل بنكي")
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return SupplierTransaction{}, fmt.Errorf("begin supplier payment: %w", err)
	}
	defer tx.Rollback()
	name, err := supplierNameTx(ctx, tx, p.SupplierID)
	if err != nil {
		return SupplierTransaction{}, err
	}
	if p.WalletID > 0 {
		label := "دفعة للمورد: " + name
		if p.Note != "" {
			label += " — " + p.Note
		}
		if err := guardedWalletOutTx(ctx, tx, p.WalletID, p.Amount, label, p.CreatedBy); err != nil {
			return SupplierTransaction{}, err
		}
	}
	txn, err := applySupplierDeltaTx(ctx, tx, SupplierTransaction{
		SupplierID: p.SupplierID, Kind: SupplierPaymentKind, Amount: p.Amount,
		BalanceDelta: -p.Amount, Note: p.Note, PaymentMethod: p.PaymentMethod,
		Reference: p.Reference, WalletID: p.WalletID,
		BranchID: p.BranchID, CreatedBy: p.CreatedBy,
	})
	if err != nil {
		return SupplierTransaction{}, err
	}
	if err := s.logCreateTx(ctx, tx, p.CreatedBy, "supplier.payment", "supplier", txn.PublicID, p.BranchID); err != nil {
		return SupplierTransaction{}, err
	}
	if err := tx.Commit(); err != nil {
		return SupplierTransaction{}, fmt.Errorf("commit supplier payment: %w", err)
	}
	txn.SupplierName = name
	return txn, nil
}

// AddSupplierAdjustment records a credit note (balance -= amount)
// or debit note (balance += amount) with a required note. No
// wallet movement — an adjustment is not cash.
func (s *Store) AddSupplierAdjustment(ctx context.Context, a SupplierAdjustment) (SupplierTransaction, error) {
	if a.Amount <= 0 {
		return SupplierTransaction{}, validationErrorf("مبلغ الإشعار لازم يكون أكبر من صفر")
	}
	a.Note = strings.TrimSpace(a.Note)
	if a.Note == "" {
		return SupplierTransaction{}, validationErrorf("اكتب سبب الإشعار — التسوية من غير سبب ما تتسجلش")
	}
	var delta money.Piaster
	switch a.Kind {
	case SupplierCreditNote:
		delta = -a.Amount
	case SupplierDebitNote:
		delta = a.Amount
	default:
		return SupplierTransaction{}, validationErrorf("نوع الإشعار لازم يكون دائن أو مدين")
	}
	if a.BranchID <= 0 {
		a.BranchID = 1
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return SupplierTransaction{}, fmt.Errorf("begin supplier adjustment: %w", err)
	}
	defer tx.Rollback()
	name, err := supplierNameTx(ctx, tx, a.SupplierID)
	if err != nil {
		return SupplierTransaction{}, err
	}
	txn, err := applySupplierDeltaTx(ctx, tx, SupplierTransaction{
		SupplierID: a.SupplierID, Kind: a.Kind, Amount: a.Amount,
		BalanceDelta: delta, Note: a.Note, BranchID: a.BranchID, CreatedBy: a.CreatedBy,
	})
	if err != nil {
		return SupplierTransaction{}, err
	}
	if err := s.logCreateTx(ctx, tx, a.CreatedBy, "supplier.adjustment", "supplier", txn.PublicID, a.BranchID); err != nil {
		return SupplierTransaction{}, err
	}
	if err := tx.Commit(); err != nil {
		return SupplierTransaction{}, fmt.Errorf("commit supplier adjustment: %w", err)
	}
	txn.SupplierName = name
	return txn, nil
}

func supplierNameTx(ctx context.Context, tx *sql.Tx, supplierID int64) (string, error) {
	var name string
	err := tx.QueryRowContext(ctx, `SELECT name FROM suppliers WHERE id = ?`, supplierID).Scan(&name)
	if errors.Is(err, sql.ErrNoRows) {
		return "", ErrSupplierNotFound
	}
	if err != nil {
		return "", fmt.Errorf("supplier lookup: %w", err)
	}
	return name, nil
}

// applySupplierDeltaTx updates suppliers.balance and inserts the
// transaction row inside tx.
func applySupplierDeltaTx(ctx context.Context, tx *sql.Tx, txn SupplierTransaction) (SupplierTransaction, error) {
	if _, err := tx.ExecContext(ctx,
		`UPDATE suppliers SET balance = balance + ? WHERE id = ?`,
		int64(txn.BalanceDelta), txn.SupplierID); err != nil {
		return SupplierTransaction{}, fmt.Errorf("update supplier balance: %w", err)
	}
	publicID, err := newPublicID()
	if err != nil {
		return SupplierTransaction{}, fmt.Errorf("generate supplier transaction public id: %w", err)
	}
	var walletID sql.NullInt64
	if txn.WalletID > 0 {
		walletID = sql.NullInt64{Int64: txn.WalletID, Valid: true}
	}
	res, err := tx.ExecContext(ctx,
		`INSERT INTO supplier_transactions
		   (public_id, supplier_id, kind, amount, balance_delta, note, payment_method, reference, wallet_id, branch_id, created_by)
		 VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		publicID, txn.SupplierID, txn.Kind, int64(txn.Amount), int64(txn.BalanceDelta),
		txn.Note, txn.PaymentMethod, txn.Reference, walletID, txn.BranchID, txn.CreatedBy)
	if err != nil {
		return SupplierTransaction{}, fmt.Errorf("insert supplier transaction: %w", err)
	}
	id, err := res.LastInsertId()
	if err != nil {
		return SupplierTransaction{}, fmt.Errorf("supplier transaction row id: %w", err)
	}
	txn.ID = id
	txn.PublicID = publicID
	// Adjustment notes carry a human number derived from the row
	// id (unique by construction): CN-000123 credit, DN-000123 debit.
	if txn.Kind == SupplierCreditNote || txn.Kind == SupplierDebitNote {
		prefix := "CN"
		if txn.Kind == SupplierDebitNote {
			prefix = "DN"
		}
		txn.NoteNumber = fmt.Sprintf("%s-%06d", prefix, id)
		if _, err := tx.ExecContext(ctx,
			`UPDATE supplier_transactions SET note_number = ? WHERE id = ?`,
			txn.NoteNumber, id); err != nil {
			return SupplierTransaction{}, fmt.Errorf("set supplier note number: %w", err)
		}
	}
	if err := tx.QueryRowContext(ctx,
		`SELECT created_at FROM supplier_transactions WHERE id = ?`, id).Scan(&txn.CreatedAt); err != nil {
		return SupplierTransaction{}, fmt.Errorf("read supplier transaction created_at: %w", err)
	}
	return txn, nil
}

// guardedWalletOutTx inserts an 'out' movement only when the
// wallet exists AND its computed balance covers amount — the
// AddExpense guarded-insert pattern, shared by supplier payments
// and wallet transfers. Refusals store nothing.
func guardedWalletOutTx(ctx context.Context, tx *sql.Tx, walletID int64, amount money.Piaster, label string, createdBy int64) error {
	return guardedWalletOutTransferTx(ctx, tx, walletID, amount, label, createdBy, "")
}

func guardedWalletOutTransferTx(ctx context.Context, tx *sql.Tx, walletID int64, amount money.Piaster, label string, createdBy int64, transferID string) error {
	var transferArg sql.NullString
	if transferID != "" {
		transferArg = sql.NullString{String: transferID, Valid: true}
	}
	res, err := tx.ExecContext(ctx,
		`INSERT INTO movements (wallet_id, kind, amount, label, branch_id, created_by, transfer_id)
		 SELECT w.id, 'out', ?, ?, w.branch_id, ?, ?
		 FROM wallets w
		 WHERE w.id = ? AND (`+walletBalanceExpr+`) >= ?`,
		int64(amount), label, createdBy, transferArg, walletID, int64(amount))
	if err != nil {
		return fmt.Errorf("insert guarded wallet out: %w", err)
	}
	affected, err := res.RowsAffected()
	if err != nil {
		return fmt.Errorf("guarded wallet out rows: %w", err)
	}
	if affected == 0 {
		var exists int
		err := tx.QueryRowContext(ctx, `SELECT 1 FROM wallets WHERE id = ?`, walletID).Scan(&exists)
		if errors.Is(err, sql.ErrNoRows) {
			return ErrWalletNotFound
		}
		if err != nil {
			return fmt.Errorf("wallet lookup: %w", err)
		}
		return ErrInsufficientWalletBalance
	}
	return nil
}

// ListSupplierTransactions returns the most recent supplier
// payments/adjustments across the tenant, newest first.
func (s *Store) ListSupplierTransactions(ctx context.Context, limit int) ([]SupplierTransaction, error) {
	if limit <= 0 {
		limit = 50
	}
	rows, err := s.db.QueryContext(ctx,
		`SELECT t.id, t.public_id, t.supplier_id, sup.name, t.kind, t.amount,
		        t.balance_delta, t.note, t.payment_method, t.reference, t.note_number,
		        t.wallet_id, t.branch_id, t.created_by, t.created_at
		 FROM supplier_transactions t JOIN suppliers sup ON sup.id = t.supplier_id
		 ORDER BY t.id DESC LIMIT ?`, limit)
	if err != nil {
		return nil, fmt.Errorf("list supplier transactions: %w", err)
	}
	defer rows.Close()
	var txns []SupplierTransaction
	for rows.Next() {
		var txn SupplierTransaction
		var amount, delta int64
		var walletID sql.NullInt64
		if err := rows.Scan(&txn.ID, &txn.PublicID, &txn.SupplierID, &txn.SupplierName,
			&txn.Kind, &amount, &delta, &txn.Note, &txn.PaymentMethod, &txn.Reference,
			&txn.NoteNumber, &walletID, &txn.BranchID,
			&txn.CreatedBy, &txn.CreatedAt); err != nil {
			return nil, fmt.Errorf("scan supplier transaction: %w", err)
		}
		txn.Amount = money.Piaster(amount)
		txn.BalanceDelta = money.Piaster(delta)
		txn.WalletID = walletID.Int64
		txns = append(txns, txn)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("list supplier transactions: %w", err)
	}
	return txns, nil
}
