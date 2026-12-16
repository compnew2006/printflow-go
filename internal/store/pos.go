// POS cashier (EgyPrint item 1): terminals, shifts, payment methods
// with an optional fee %, a product grid, refunds from shift orders,
// and close reconciliation (expected vs actual per kind + variance).
//
// REUSE, no parallel systems: the cart is a normal draft invoice
// (CreateDraft — so the invoices/month limit applies — plus AddLine),
// checkout is finaliseTx + recordPaymentTx in ONE transaction (number,
// work order, payment row, treasury movement, activity), the grid
// lists the existing catalog (papers + finishing services) alongside
// POS-only products, area lines price through pricing.OutdoorCost,
// and refunds write the treasury 'out' movement through
// AddMovementTx. pos_sales (migration 039) only links the resulting
// invoice to the shift/method that took the money.
//
// Money is int64 piasters; every total is computed server-side from
// stored lines/prices — a posted price is only ever read for a custom
// line, never for a catalog/POS product. The method fee is basis
// points (integer): the surcharge is that % of the VAT-inclusive
// sale total, rounded half-up to whole piasters exactly, stored on
// the invoice (invoices.fee_amount, migration 042 — never an invoice
// line, whose discount+VAT pass makes some surcharges unreachable)
// and mirrored in pos_sales.fee_amount.
package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"math"
	"strings"
	"time"

	"printflow-go/internal/money"
	"printflow-go/internal/pricing"
)

// POS payment-method kinds. 'transfer' maps to the payments table's
// 'bank' code at checkout; cash/card keep their codes.
const (
	POSMethodCash     = "cash"
	POSMethodCard     = "card"
	POSMethodTransfer = "transfer"
)

// POS product kinds: per piece, or per m² with a dimension dialog.
const (
	POSProductUnit   = "unit"
	POSProductArea   = "area"
	POSProductLinear = "linear" // per linear metre (EgyPrint item 3)
)

// Grid item sources: a POS product, or an existing catalog row.
const (
	POSSourceProduct   = "product"
	POSSourcePaper     = "paper"
	POSSourceFinishing = "finishing"
)

// Shift statuses and pos_sales kinds (migration 039 CHECKs).
const (
	POSShiftOpen   = "open"
	POSShiftClosed = "closed"
	POSSaleSale    = "sale"
	POSSaleRefund  = "refund"
)

// ErrPOSNotFound is returned for an unknown — or out-of-branch-scope —
// terminal/shift/method/product/sale: foreign and unknown look alike.
var ErrPOSNotFound = errors.New("العنصر غير موجود")

// POSTerminal is one cashier terminal in a branch.
type POSTerminal struct {
	ID       int64
	PublicID string
	Name     string
	BranchID int64
	Active   bool
}

// POSPaymentMethod is one tender type: kind cash/card/transfer, an
// optional fee in basis points (250 = 2.5%), and the treasury wallet
// the money lands in (0 = none, no movement written).
type POSPaymentMethod struct {
	ID       int64
	PublicID string
	Name     string
	Kind     string
	FeeBps   int
	WalletID int64
	BranchID int64
	Active   bool
}

// FeeLabel renders the fee percent for display ("2.5%" / "0%").
func (m POSPaymentMethod) FeeLabel() string {
	whole, frac := m.FeeBps/100, m.FeeBps%100
	if frac == 0 {
		return fmt.Sprintf("%d%%", whole)
	}
	return strings.TrimRight(fmt.Sprintf("%d.%02d", whole, frac), "0") + "%"
}

// posUniqueOrWrap maps a UNIQUE-constraint refusal to the friendly
// duplicate-name validation message, and lets every other storage
// failure surface as the internal error it is (never masked as a
// duplicate).
func posUniqueOrWrap(err error, dupMsg, wrap string) error {
	if strings.Contains(err.Error(), "UNIQUE constraint failed") {
		return validationErrorf("%s", dupMsg)
	}
	return fmt.Errorf("%s: %w", wrap, err)
}

// KindLabel is the Arabic display name of the method kind.
func (m POSPaymentMethod) KindLabel() string { return POSMethodKindLabel(m.Kind) }

// POSMethodKindLabel is the Arabic display name of a method kind.
func POSMethodKindLabel(kind string) string {
	switch kind {
	case POSMethodCash:
		return "كاش"
	case POSMethodCard:
		return "كارت"
	case POSMethodTransfer:
		return "تحويل"
	default:
		return kind
	}
}

// POSProduct is one grid item. Source says where it lives: a POS
// product (unit/area), a catalog paper (price per sheet) or a catalog
// finishing service (its rate). Price is piasters — per piece, per
// m² for area, per sheet/rate for catalog rows.
type POSProduct struct {
	ID       int64
	PublicID string
	Name     string
	Kind     string
	Price    money.Piaster
	// Optional per-level prices + minimum billable area (migration
	// 044); nil/0 = retail fallback / no minimum.
	PriceTrade     *money.Piaster
	PriceWholesale *money.Piaster
	MinAreaM2      float64
	BranchID       int64
	Active         bool
	Source         string
	// Category groups the storefront grid (migration 074); assigned
	// from store admin, empty = uncategorised. POS ignores it.
	Category string
}

// POSShift is one cashier shift. Expected*/Actual* are the close
// snapshot (zero while open — live expected comes from
// POSShiftTotals); variance is derived, never stored.
type POSShift struct {
	ID               int64
	PublicID         string
	TerminalID       int64
	TerminalName     string
	BranchID         int64
	Status           string
	OpeningFloat     money.Piaster
	OpenedBy         int64
	OpenedAt         string
	DraftInvoiceID   int64
	ExpectedCash     money.Piaster
	ExpectedCard     money.Piaster
	ExpectedTransfer money.Piaster
	ActualCash       money.Piaster
	ActualCard       money.Piaster
	ActualTransfer   money.Piaster
	ClosedBy         int64
	ClosedAt         string
}

// VarianceCash/Card/Transfer is actual - expected at close.
func (sh POSShift) VarianceCash() money.Piaster     { return sh.ActualCash - sh.ExpectedCash }
func (sh POSShift) VarianceCard() money.Piaster     { return sh.ActualCard - sh.ExpectedCard }
func (sh POSShift) VarianceTransfer() money.Piaster { return sh.ActualTransfer - sh.ExpectedTransfer }

// POSSale is one pos_sales row: a sale (its finalised invoice, the
// amount paid incl. fee, the fee part) or a refund against a sale.
// Refunded is filled by ListPOSSales/ListPOSRefundableSales for sale rows.
type POSSale struct {
	ID            int64
	PublicID      string
	ShiftID       int64
	InvoiceID     int64
	InvoiceNumber string
	MethodKind    string
	MethodName    string
	Caption       string // sale statement (بيان), "" when none
	Kind          string
	Amount        money.Piaster
	FeeAmount     money.Piaster
	Refunded      money.Piaster
	BranchID      int64
	CreatedBy     int64
	CreatedAt     string
}

// POSShiftTotals is a shift's live expected money per kind: cash
// includes the opening float; refunds subtract from their kind.
type POSShiftTotals struct {
	ExpectedCash     money.Piaster
	ExpectedCard     money.Piaster
	ExpectedTransfer money.Piaster
	SalesCount       int
	RefundsCount     int
}

// POSLineInput is one add-to-cart request. A product line names its
// source + public id (price read from the DB, never the caller); an
// area product also carries the dimension-dialog width/height in
// metres. A custom line (ProductPublicID empty) carries its own label
// and unit price — the only caller-priced line.
type POSLineInput struct {
	Source          string
	ProductPublicID string
	Qty             int
	WidthM          float64
	HeightM         float64
	CustomLabel     string
	CustomUnitPrice money.Piaster
	// PriceLevel selects the catalog price level server-side (the
	// form sends only the level name, never a price). "" = retail;
	// a customer linked to the cart invoice overrides it.
	PriceLevel string
}

// POSCartLine is one cart (draft invoice) line for display.
type POSCartLine struct {
	Label     string
	Qty       int
	UnitPrice money.Piaster
	Total     money.Piaster
}

func posBranch(branchID int64) int64 {
	if branchID <= 0 {
		return 1
	}
	return branchID
}

// IsPOSDefaultMethod reports whether (name, kind) is one of the
// three seeded default methods EnsurePOSDefaults auto-links. A
// custom method (e.g. «فيزا») is never auto-linked: created without
// a wallet it stays unlinked and checkout refuses it until the
// owner links it — that refusal is deliberate.
func IsPOSDefaultMethod(name, kind string) bool {
	switch kind {
	case POSMethodCash:
		return name == "كاش"
	case POSMethodCard:
		return name == "كارت"
	case POSMethodTransfer:
		return name == "تحويل"
	}
	return false
}

// checkCashWalletKind refuses linking a cash-kind method to a
// non-cash wallet: cash taken at the till must land in a cash
// drawer, never silently in a bank account (Instinct v0.6.3).
// Card/transfer methods keep the owner's choice of wallet.
func checkCashWalletKind(methodKind, walletKind string) error {
	if methodKind == POSMethodCash && walletKind != "cash" {
		return validationErrorf("وسيلة الدفع الكاش لازم تتربط بخزنة كاش مش بمحفظة بنكية — اختار خزنة كاش من إعدادات نقطة البيع")
	}
	return nil
}

// EnsurePOSDefaults seeds a branch's default terminal + cash/card/
// transfer methods when missing (branch 1 is seeded by migration 039;
// a branch created later gets them on its first explicit shift-open
// POST — rendering the POS page never calls this). Idempotent via
// the UNIQUE(branch_id, name) constraints. It also guarantees all
// three seeded defaults are wallet-linked, so a fresh tenant sells
// with no manual linking step (owner walkthrough, fix 2): a branch
// with no wallet gets the default «خزنة الكاشير», and unlinked
// cash-kind methods link ONLY to a cash-type wallet and only when
// the branch has exactly one — the oldest wallet regardless of
// type could be a bank account, landing cash sales in the bank
// (Instinct v0.6.3 on #256; migration 078 had the same flaw for
// existing tenants, whose wrong links are flagged, never silently
// re-linked or redistributed). Only bank wallets, or several cash
// wallets, leave cash unlinked for an explicit owner choice in POS
// settings (warning + checkout refusal meanwhile). The seeded
// «كارت»/«تحويل» defaults link to the branch's earliest bank
// wallet, creating «حساب بنكي» when the branch has none — card and
// transfer money must not land in the cash drawer. Custom methods
// are never auto-linked; the POS page warns while they are
// unlinked and checkout refuses them.
func (s *Store) EnsurePOSDefaults(ctx context.Context, branchID int64) error {
	branchID = posBranch(branchID)
	for _, seed := range []struct{ table, name, kind string }{
		{"pos_terminals", "كاشير 1", ""},
		{"pos_payment_methods", "كاش", POSMethodCash},
		{"pos_payment_methods", "كارت", POSMethodCard},
		{"pos_payment_methods", "تحويل", POSMethodTransfer},
	} {
		publicID, err := newPublicID()
		if err != nil {
			return fmt.Errorf("generate pos default public id: %w", err)
		}
		var q string
		var args []any
		if seed.kind == "" {
			q = `INSERT OR IGNORE INTO pos_terminals (public_id, name, branch_id) VALUES (?, ?, ?)`
			args = []any{publicID, seed.name, branchID}
		} else {
			q = `INSERT OR IGNORE INTO pos_payment_methods (public_id, name, kind, fee_bps, branch_id) VALUES (?, ?, ?, 0, ?)`
			args = []any{publicID, seed.name, seed.kind, branchID}
		}
		if _, err := s.db.ExecContext(ctx, q, args...); err != nil {
			return fmt.Errorf("seed pos default %s: %w", seed.name, err)
		}
	}
	walletPublicID, err := newPublicID()
	if err != nil {
		return fmt.Errorf("generate pos default wallet public id: %w", err)
	}
	if _, err := s.db.ExecContext(ctx,
		`INSERT INTO wallets (public_id, name, kind, branch_id)
		 SELECT ?, 'خزنة الكاشير', 'cash', ?
		 WHERE NOT EXISTS (SELECT 1 FROM wallets WHERE branch_id = ?)`,
		walletPublicID, branchID, branchID); err != nil {
		return fmt.Errorf("seed pos default wallet: %w", err)
	}
	if _, err := s.db.ExecContext(ctx,
		`UPDATE pos_payment_methods
		 SET wallet_id = (SELECT id FROM wallets
		                  WHERE branch_id = ? AND kind = 'cash')
		 WHERE branch_id = ? AND kind = 'cash' AND wallet_id IS NULL
		   AND (SELECT COUNT(*) FROM wallets
		        WHERE branch_id = ? AND kind = 'cash') = 1`,
		branchID, branchID, branchID); err != nil {
		return fmt.Errorf("link pos cash method wallet: %w", err)
	}
	// Seeded card/transfer defaults: bank wallet, created only
	// while one of them is actually unlinked (a branch whose
	// owner already linked them gets no surprise wallet).
	bankPublicID, err := newPublicID()
	if err != nil {
		return fmt.Errorf("generate pos default bank wallet public id: %w", err)
	}
	if _, err := s.db.ExecContext(ctx,
		`INSERT INTO wallets (public_id, name, kind, branch_id)
		 SELECT ?, 'حساب بنكي', 'bank', ?
		 WHERE NOT EXISTS (SELECT 1 FROM wallets WHERE branch_id = ? AND kind = 'bank')
		   AND EXISTS (SELECT 1 FROM pos_payment_methods
		               WHERE branch_id = ? AND wallet_id IS NULL
		                 AND ((name = 'كارت' AND kind = 'card')
		                   OR (name = 'تحويل' AND kind = 'transfer')))`,
		bankPublicID, branchID, branchID, branchID); err != nil {
		return fmt.Errorf("seed pos default bank wallet: %w", err)
	}
	if _, err := s.db.ExecContext(ctx,
		`UPDATE pos_payment_methods
		 SET wallet_id = (SELECT MIN(id) FROM wallets WHERE branch_id = ? AND kind = 'bank')
		 WHERE branch_id = ? AND wallet_id IS NULL
		   AND ((name = 'كارت' AND kind = 'card')
		     OR (name = 'تحويل' AND kind = 'transfer'))`,
		branchID, branchID); err != nil {
		return fmt.Errorf("link pos card/transfer method wallet: %w", err)
	}
	return nil
}

// CreatePOSTerminal adds a terminal to a branch (unique name there).
func (s *Store) CreatePOSTerminal(ctx context.Context, name string, branchID, actorID int64) (POSTerminal, error) {
	name = strings.TrimSpace(name)
	if name == "" {
		return POSTerminal{}, validationErrorf("اسم نقطة البيع مطلوب")
	}
	branchID = posBranch(branchID)
	publicID, err := newPublicID()
	if err != nil {
		return POSTerminal{}, fmt.Errorf("generate terminal public id: %w", err)
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return POSTerminal{}, fmt.Errorf("begin create terminal: %w", err)
	}
	defer tx.Rollback()
	res, err := tx.ExecContext(ctx,
		`INSERT INTO pos_terminals (public_id, name, branch_id) VALUES (?, ?, ?)`,
		publicID, name, branchID)
	if err != nil {
		return POSTerminal{}, posUniqueOrWrap(err, "نقطة بيع بنفس الاسم موجودة في الفرع ده", "insert pos terminal")
	}
	id, _ := res.LastInsertId()
	if err := s.logCreateTx(ctx, tx, actorID, "pos.terminal.create", "pos_terminal", publicID, branchID); err != nil {
		return POSTerminal{}, err
	}
	if err := tx.Commit(); err != nil {
		return POSTerminal{}, fmt.Errorf("commit create terminal: %w", err)
	}
	return POSTerminal{ID: id, PublicID: publicID, Name: name, BranchID: branchID, Active: true}, nil
}

// ListPOSTerminals returns the terminals visible under sc.
func (s *Store) ListPOSTerminals(ctx context.Context, sc BranchScope) ([]POSTerminal, error) {
	query := `SELECT id, public_id, name, branch_id, active FROM pos_terminals WHERE active = 1`
	var args []any
	if clause, cargs := BranchScopeClause(sc); clause != "" {
		query += " AND " + clause
		args = append(args, cargs...)
	}
	rows, err := s.db.QueryContext(ctx, query+" ORDER BY branch_id, id", args...)
	if err != nil {
		return nil, fmt.Errorf("list pos terminals: %w", err)
	}
	defer rows.Close()
	var out []POSTerminal
	for rows.Next() {
		var t POSTerminal
		var active int
		if err := rows.Scan(&t.ID, &t.PublicID, &t.Name, &t.BranchID, &active); err != nil {
			return nil, fmt.Errorf("scan pos terminal: %w", err)
		}
		t.Active = active == 1
		out = append(out, t)
	}
	return out, rows.Err()
}

// CountPOSTerminals counts every terminal in a branch, active or
// not. Shift-open uses it to tell a truly fresh branch (no
// terminals at all — provisioning must create the default) from a
// branch whose terminals are all inactive (an empty pick there is
// a refusal that must provision nothing).
func (s *Store) CountPOSTerminals(ctx context.Context, branchID int64) (int, error) {
	var n int
	if err := s.db.QueryRowContext(ctx,
		`SELECT COUNT(*) FROM pos_terminals WHERE branch_id = ?`,
		posBranch(branchID)).Scan(&n); err != nil {
		return 0, fmt.Errorf("count pos terminals: %w", err)
	}
	return n, nil
}

// CreatePOSPaymentMethod adds a tender type. Kind must be
// cash/card/transfer, fee 0..10000 bps, and a named wallet must sit
// in the method's branch (the payment rule, checked up front).
func (s *Store) CreatePOSPaymentMethod(ctx context.Context, m POSPaymentMethod, actorID int64) (POSPaymentMethod, error) {
	m.Name = strings.TrimSpace(m.Name)
	if m.Name == "" {
		return POSPaymentMethod{}, validationErrorf("اسم وسيلة الدفع مطلوب")
	}
	switch m.Kind {
	case POSMethodCash, POSMethodCard, POSMethodTransfer:
	default:
		return POSPaymentMethod{}, validationErrorf("نوع وسيلة الدفع لازم يكون كاش أو كارت أو تحويل")
	}
	if m.FeeBps < 0 || m.FeeBps > 10000 {
		return POSPaymentMethod{}, validationErrorf("نسبة الرسوم لازم تكون من 0 لـ 100%%")
	}
	m.BranchID = posBranch(m.BranchID)
	publicID, err := newPublicID()
	if err != nil {
		return POSPaymentMethod{}, fmt.Errorf("generate pos method public id: %w", err)
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return POSPaymentMethod{}, fmt.Errorf("begin create pos method: %w", err)
	}
	defer tx.Rollback()
	var walletArg any
	if m.WalletID > 0 {
		var walletBranch int64
		var walletKind string
		err := tx.QueryRowContext(ctx, "SELECT branch_id, kind FROM wallets WHERE id = ?", m.WalletID).Scan(&walletBranch, &walletKind)
		if errors.Is(err, sql.ErrNoRows) {
			return POSPaymentMethod{}, ErrWalletNotFound
		}
		if err != nil {
			return POSPaymentMethod{}, fmt.Errorf("pos method wallet lookup: %w", err)
		}
		if walletBranch != m.BranchID {
			return POSPaymentMethod{}, validationErrorf("المحفظة دي من فرع تاني غير فرع وسيلة الدفع")
		}
		if err := checkCashWalletKind(m.Kind, walletKind); err != nil {
			return POSPaymentMethod{}, err
		}
		walletArg = m.WalletID
	}
	res, err := tx.ExecContext(ctx,
		`INSERT INTO pos_payment_methods (public_id, name, kind, fee_bps, wallet_id, branch_id)
		 VALUES (?, ?, ?, ?, ?, ?)`,
		publicID, m.Name, m.Kind, m.FeeBps, walletArg, m.BranchID)
	if err != nil {
		return POSPaymentMethod{}, posUniqueOrWrap(err, "وسيلة دفع بنفس الاسم موجودة في الفرع ده", "insert pos method")
	}
	id, _ := res.LastInsertId()
	if err := s.logCreateTx(ctx, tx, actorID, "pos.method.create", "pos_payment_method", publicID, m.BranchID); err != nil {
		return POSPaymentMethod{}, err
	}
	if err := tx.Commit(); err != nil {
		return POSPaymentMethod{}, fmt.Errorf("commit create pos method: %w", err)
	}
	m.ID, m.PublicID, m.Active = id, publicID, true
	return m, nil
}

// SetPOSPaymentMethodWallet (re)links a payment method to a
// treasury wallet of the method's own branch — the visible fix for
// a method seeded/created without a wallet, whose sales wrote no
// treasury movement. The method must be visible under sc; an
// unknown method is ErrPOSNotFound, an unknown wallet
// ErrWalletNotFound, a cross-branch wallet ErrValidation.
func (s *Store) SetPOSPaymentMethodWallet(ctx context.Context, methodPublicID string, walletID int64, sc BranchScope, actorID int64) (POSPaymentMethod, error) {
	if walletID <= 0 {
		return POSPaymentMethod{}, validationErrorf("اختار محفظة الخزينة اللي هتتربط بيها وسيلة الدفع")
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return POSPaymentMethod{}, fmt.Errorf("begin set pos method wallet: %w", err)
	}
	defer tx.Rollback()
	var m POSPaymentMethod
	var active int
	err = tx.QueryRowContext(ctx,
		`SELECT id, public_id, name, kind, fee_bps, COALESCE(wallet_id, 0), branch_id, active
		 FROM pos_payment_methods WHERE public_id = ?`, methodPublicID,
	).Scan(&m.ID, &m.PublicID, &m.Name, &m.Kind, &m.FeeBps, &m.WalletID, &m.BranchID, &active)
	if errors.Is(err, sql.ErrNoRows) {
		return POSPaymentMethod{}, ErrPOSNotFound
	}
	if err != nil {
		return POSPaymentMethod{}, fmt.Errorf("pos method lookup: %w", err)
	}
	if !sc.CrossBranch && m.BranchID != sc.BranchID {
		return POSPaymentMethod{}, ErrPOSNotFound
	}
	var walletBranch int64
	var walletKind string
	err = tx.QueryRowContext(ctx, "SELECT branch_id, kind FROM wallets WHERE id = ?", walletID).Scan(&walletBranch, &walletKind)
	if errors.Is(err, sql.ErrNoRows) {
		return POSPaymentMethod{}, ErrWalletNotFound
	}
	if err != nil {
		return POSPaymentMethod{}, fmt.Errorf("pos method wallet lookup: %w", err)
	}
	if walletBranch != m.BranchID {
		return POSPaymentMethod{}, validationErrorf("المحفظة دي من فرع تاني غير فرع وسيلة الدفع")
	}
	if err := checkCashWalletKind(m.Kind, walletKind); err != nil {
		return POSPaymentMethod{}, err
	}
	if _, err := tx.ExecContext(ctx,
		`UPDATE pos_payment_methods SET wallet_id = ? WHERE id = ?`, walletID, m.ID); err != nil {
		return POSPaymentMethod{}, fmt.Errorf("set pos method wallet: %w", err)
	}
	if err := s.logCreateTx(ctx, tx, actorID, "pos.method.wallet", "pos_payment_method", m.PublicID, m.BranchID); err != nil {
		return POSPaymentMethod{}, err
	}
	if err := tx.Commit(); err != nil {
		return POSPaymentMethod{}, fmt.Errorf("commit set pos method wallet: %w", err)
	}
	m.WalletID, m.Active = walletID, active == 1
	return m, nil
}

// ListPOSPaymentMethods returns the active methods visible under sc.
func (s *Store) ListPOSPaymentMethods(ctx context.Context, sc BranchScope) ([]POSPaymentMethod, error) {
	query := `SELECT id, public_id, name, kind, fee_bps, COALESCE(wallet_id, 0), branch_id, active
	          FROM pos_payment_methods WHERE active = 1`
	var args []any
	if clause, cargs := BranchScopeClause(sc); clause != "" {
		query += " AND " + clause
		args = append(args, cargs...)
	}
	rows, err := s.db.QueryContext(ctx, query+" ORDER BY branch_id, id", args...)
	if err != nil {
		return nil, fmt.Errorf("list pos methods: %w", err)
	}
	defer rows.Close()
	var out []POSPaymentMethod
	for rows.Next() {
		var m POSPaymentMethod
		var active int
		if err := rows.Scan(&m.ID, &m.PublicID, &m.Name, &m.Kind, &m.FeeBps, &m.WalletID, &m.BranchID, &active); err != nil {
			return nil, fmt.Errorf("scan pos method: %w", err)
		}
		m.Active = active == 1
		out = append(out, m)
	}
	return out, rows.Err()
}

// validatePOSProduct is the shared create/edit field validation for
// a pos_products row (catalog tabs edit the same row the POS grid
// sells — one validation, never two copies drifting apart).
func validatePOSProduct(p *POSProduct) error {
	p.Name = strings.TrimSpace(p.Name)
	if p.Name == "" {
		return validationErrorf("اسم المنتج مطلوب")
	}
	if p.Kind == "" {
		p.Kind = POSProductUnit
	}
	if p.Kind != POSProductUnit && p.Kind != POSProductArea && p.Kind != POSProductLinear {
		return validationErrorf("نوع المنتج لازم يكون بالقطعة أو بالمتر المربع أو بالمتر الطولي")
	}
	for _, lp := range []*money.Piaster{p.PriceTrade, p.PriceWholesale} {
		if lp != nil && *lp < 0 {
			return validationErrorf("سعر المنتج ما ينفعش يكون بالسالب")
		}
	}
	if p.MinAreaM2 < 0 {
		return validationErrorf("الحد الأدنى للمساحة ما ينفعش يكون بالسالب")
	}
	if p.Price < 0 {
		return validationErrorf("سعر المنتج ما ينفعش يكون بالسالب")
	}
	return nil
}

// CreatePOSProduct adds a grid product (unit or area-priced).
func (s *Store) CreatePOSProduct(ctx context.Context, p POSProduct, actorID int64) (POSProduct, error) {
	if err := validatePOSProduct(&p); err != nil {
		return POSProduct{}, err
	}
	p.BranchID = posBranch(p.BranchID)
	publicID, err := newPublicID()
	if err != nil {
		return POSProduct{}, fmt.Errorf("generate pos product public id: %w", err)
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return POSProduct{}, fmt.Errorf("begin create pos product: %w", err)
	}
	defer tx.Rollback()
	res, err := tx.ExecContext(ctx,
		`INSERT INTO pos_products (public_id, name, kind, price, price_trade, price_wholesale, min_area_x10000, branch_id)
		 VALUES (?, ?, ?, ?, ?, ?, ?, ?)`,
		publicID, p.Name, p.Kind, int64(p.Price), levelArg(p.PriceTrade), levelArg(p.PriceWholesale),
		int64(p.MinAreaM2*10_000+0.5), p.BranchID)
	if err != nil {
		return POSProduct{}, posUniqueOrWrap(err, "منتج بنفس الاسم موجود في الفرع ده", "insert pos product")
	}
	id, _ := res.LastInsertId()
	if err := s.logCreateTx(ctx, tx, actorID, "pos.product.create", "pos_product", publicID, p.BranchID); err != nil {
		return POSProduct{}, err
	}
	if err := tx.Commit(); err != nil {
		return POSProduct{}, fmt.Errorf("commit create pos product: %w", err)
	}
	p.ID, p.PublicID, p.Active, p.Source = id, publicID, true, POSSourceProduct
	return p, nil
}

// ListPOSProducts is the product grid: POS products in scope plus the
// existing catalog (papers at price/sheet, finishing services at
// their rate — tenant-wide like the catalog itself), filtered by a
// name search q (empty = all). Prices are read here, server-side.
func (s *Store) ListPOSProducts(ctx context.Context, sc BranchScope, q string) ([]POSProduct, error) {
	q = strings.TrimSpace(q)
	like := "%" + strings.NewReplacer(`\`, `\\`, `%`, `\%`, `_`, `\_`).Replace(q) + "%"
	var out []POSProduct

	query := `SELECT id, public_id, name, kind, price, price_trade, price_wholesale, min_area_x10000, branch_id FROM pos_products WHERE active = 1`
	args := []any{}
	if clause, cargs := BranchScopeClause(sc); clause != "" {
		query += " AND " + clause
		args = append(args, cargs...)
	}
	if q != "" {
		query += ` AND name LIKE ? ESCAPE '\'`
		args = append(args, like)
	}
	rows, err := s.db.QueryContext(ctx, query+" ORDER BY name, id", args...)
	if err != nil {
		return nil, fmt.Errorf("list pos products: %w", err)
	}
	for rows.Next() {
		var p POSProduct
		var price, minArea int64
		var trade, wholesale sql.NullInt64
		if err := rows.Scan(&p.ID, &p.PublicID, &p.Name, &p.Kind, &price, &trade, &wholesale, &minArea, &p.BranchID); err != nil {
			rows.Close()
			return nil, fmt.Errorf("scan pos product: %w", err)
		}
		p.Price, p.Active, p.Source = money.Piaster(price), true, POSSourceProduct
		p.PriceTrade, p.PriceWholesale = levelPtr(trade), levelPtr(wholesale)
		p.MinAreaM2 = float64(minArea) / 10_000
		out = append(out, p)
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return nil, fmt.Errorf("list pos products: %w", err)
	}
	rows.Close()

	papers, err := s.ListPapers(ctx)
	if err != nil {
		return nil, err
	}
	for _, paper := range papers {
		name := fmt.Sprintf("ورق %s %d جرام (%d×%d مم)", paper.Kind, paper.GSM, paper.WidthMM, paper.HeightMM)
		if q != "" && !strings.Contains(name, q) {
			continue
		}
		out = append(out, POSProduct{
			ID: paper.ID, PublicID: paper.PublicID, Name: name, Kind: POSProductUnit,
			Price: paper.PricePerSheet, PriceTrade: paper.PriceTrade,
			PriceWholesale: paper.PriceWholesale, Active: true, Source: POSSourcePaper,
		})
	}

	finRows, err := s.db.QueryContext(ctx,
		`SELECT id, public_id, label, basis, rate, price_trade, price_wholesale FROM finishing_services ORDER BY id`)
	if err != nil {
		return nil, fmt.Errorf("list catalog finishing for pos: %w", err)
	}
	defer finRows.Close()
	for finRows.Next() {
		var id, rate int64
		var publicID, label, basis string
		var trade, wholesale sql.NullInt64
		if err := finRows.Scan(&id, &publicID, &label, &basis, &rate, &trade, &wholesale); err != nil {
			return nil, fmt.Errorf("scan catalog finishing: %w", err)
		}
		if q != "" && !strings.Contains(label, q) {
			continue
		}
		out = append(out, POSProduct{
			ID: id, PublicID: publicID, Name: label + " (" + finishingBasisLabel(basis) + ")",
			Kind: POSProductUnit, Price: money.Piaster(rate),
			PriceTrade: levelPtr(trade), PriceWholesale: levelPtr(wholesale),
			Active: true, Source: POSSourceFinishing,
		})
	}
	return out, finRows.Err()
}

func finishingBasisLabel(basis string) string {
	switch basis {
	case "per_piece":
		return "للقطعة"
	case "per_sheet":
		return "للفرخ"
	case "per_face":
		return "للوجه"
	case "flat":
		return "مبلغ ثابت"
	default:
		return basis
	}
}

// OpenPOSShift opens a shift on a terminal visible under sc with an
// opening cash float. One open shift per terminal (partial UNIQUE
// index): a second open is refused, never merged.
func (s *Store) OpenPOSShift(ctx context.Context, terminalPublicID string, sc BranchScope, openingFloat money.Piaster, actorID int64) (POSShift, error) {
	if openingFloat < 0 {
		return POSShift{}, validationErrorf("العهدة الافتتاحية ما ينفعش تكون بالسالب")
	}
	var terminal POSTerminal
	err := s.db.QueryRowContext(ctx,
		`SELECT id, public_id, name, branch_id FROM pos_terminals WHERE public_id = ? AND active = 1`,
		terminalPublicID).Scan(&terminal.ID, &terminal.PublicID, &terminal.Name, &terminal.BranchID)
	if errors.Is(err, sql.ErrNoRows) || (err == nil && !sc.CrossBranch && terminal.BranchID != sc.BranchID) {
		return POSShift{}, ErrPOSNotFound
	}
	if err != nil {
		return POSShift{}, fmt.Errorf("pos terminal lookup: %w", err)
	}
	publicID, err := newPublicID()
	if err != nil {
		return POSShift{}, fmt.Errorf("generate pos shift public id: %w", err)
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return POSShift{}, fmt.Errorf("begin open pos shift: %w", err)
	}
	defer tx.Rollback()
	if _, err := tx.ExecContext(ctx,
		`INSERT INTO pos_shifts (public_id, terminal_id, branch_id, opening_float, opened_by)
		 VALUES (?, ?, ?, ?, ?)`,
		publicID, terminal.ID, terminal.BranchID, int64(openingFloat), actorID); err != nil {
		return POSShift{}, posUniqueOrWrap(err, "نقطة البيع دي عليها وردية مفتوحة أصلًا — اقفلها الأول", "insert pos shift")
	}
	if err := s.logCreateTx(ctx, tx, actorID, "pos.shift.open", "pos_shift", publicID, terminal.BranchID); err != nil {
		return POSShift{}, err
	}
	if err := tx.Commit(); err != nil {
		return POSShift{}, fmt.Errorf("commit open pos shift: %w", err)
	}
	return s.POSShiftByPublicID(ctx, publicID, BranchScope{BranchID: terminal.BranchID})
}

const posShiftCols = `sh.id, sh.public_id, sh.terminal_id, t.name, sh.branch_id, sh.status,
	sh.opening_float, sh.opened_by, sh.opened_at, COALESCE(sh.draft_invoice_id, 0),
	COALESCE(sh.expected_cash, 0), COALESCE(sh.expected_card, 0), COALESCE(sh.expected_transfer, 0),
	COALESCE(sh.actual_cash, 0), COALESCE(sh.actual_card, 0), COALESCE(sh.actual_transfer, 0),
	COALESCE(sh.closed_by, 0), COALESCE(sh.closed_at, '')`

func scanPOSShift(row interface{ Scan(...any) error }) (POSShift, error) {
	var sh POSShift
	var float, expCash, expCard, expTransfer, actCash, actCard, actTransfer int64
	err := row.Scan(&sh.ID, &sh.PublicID, &sh.TerminalID, &sh.TerminalName, &sh.BranchID,
		&sh.Status, &float, &sh.OpenedBy, &sh.OpenedAt, &sh.DraftInvoiceID,
		&expCash, &expCard, &expTransfer, &actCash, &actCard, &actTransfer,
		&sh.ClosedBy, &sh.ClosedAt)
	if err != nil {
		return POSShift{}, err
	}
	sh.OpeningFloat = money.Piaster(float)
	sh.ExpectedCash, sh.ExpectedCard, sh.ExpectedTransfer =
		money.Piaster(expCash), money.Piaster(expCard), money.Piaster(expTransfer)
	sh.ActualCash, sh.ActualCard, sh.ActualTransfer =
		money.Piaster(actCash), money.Piaster(actCard), money.Piaster(actTransfer)
	return sh, nil
}

// POSShiftByPublicID loads one shift visible under sc; foreign and
// unknown are both ErrPOSNotFound.
func (s *Store) POSShiftByPublicID(ctx context.Context, publicID string, sc BranchScope) (POSShift, error) {
	sh, err := scanPOSShift(s.db.QueryRowContext(ctx,
		`SELECT `+posShiftCols+` FROM pos_shifts sh JOIN pos_terminals t ON t.id = sh.terminal_id
		 WHERE sh.public_id = ?`, publicID))
	if errors.Is(err, sql.ErrNoRows) || (err == nil && !sc.CrossBranch && sh.BranchID != sc.BranchID) {
		return POSShift{}, ErrPOSNotFound
	}
	if err != nil {
		return POSShift{}, fmt.Errorf("pos shift lookup: %w", err)
	}
	return sh, nil
}

// ListOpenPOSShifts returns the open shifts visible under sc, oldest
// first (the page's shift picker).
func (s *Store) ListOpenPOSShifts(ctx context.Context, sc BranchScope) ([]POSShift, error) {
	query := `SELECT ` + posShiftCols + ` FROM pos_shifts sh JOIN pos_terminals t ON t.id = sh.terminal_id
	          WHERE sh.status = 'open'`
	var args []any
	if clause, cargs := BranchScopeClause(sc); clause != "" {
		query += " AND sh." + clause
		args = append(args, cargs...)
	}
	rows, err := s.db.QueryContext(ctx, query+" ORDER BY sh.id", args...)
	if err != nil {
		return nil, fmt.Errorf("list open pos shifts: %w", err)
	}
	defer rows.Close()
	var out []POSShift
	for rows.Next() {
		sh, err := scanPOSShift(rows)
		if err != nil {
			return nil, fmt.Errorf("scan pos shift: %w", err)
		}
		out = append(out, sh)
	}
	return out, rows.Err()
}

// ListClosedPOSShifts returns recent closed shifts under sc (the
// reconciliation history), newest first, capped at limit.
func (s *Store) ListClosedPOSShifts(ctx context.Context, sc BranchScope, limit int) ([]POSShift, error) {
	if limit <= 0 || limit > 100 {
		limit = 20
	}
	query := `SELECT ` + posShiftCols + ` FROM pos_shifts sh JOIN pos_terminals t ON t.id = sh.terminal_id
	          WHERE sh.status = 'closed'`
	var args []any
	if clause, cargs := BranchScopeClause(sc); clause != "" {
		query += " AND sh." + clause
		args = append(args, cargs...)
	}
	rows, err := s.db.QueryContext(ctx, query+" ORDER BY sh.id DESC LIMIT ?", append(args, limit)...)
	if err != nil {
		return nil, fmt.Errorf("list closed pos shifts: %w", err)
	}
	defer rows.Close()
	var out []POSShift
	for rows.Next() {
		sh, err := scanPOSShift(rows)
		if err != nil {
			return nil, fmt.Errorf("scan pos shift: %w", err)
		}
		out = append(out, sh)
	}
	return out, rows.Err()
}

// posOpenShift loads a shift and requires it open (the sell/refund/
// close gate).
func (s *Store) posOpenShift(ctx context.Context, publicID string, sc BranchScope) (POSShift, error) {
	sh, err := s.POSShiftByPublicID(ctx, publicID, sc)
	if err != nil {
		return POSShift{}, err
	}
	if sh.Status != POSShiftOpen {
		return POSShift{}, validationErrorf("الوردية دي مقفولة — افتح وردية جديدة")
	}
	return sh, nil
}

// posCartFinalisedError is the explicit refusal for a cart whose
// invoice was finalised outside POS (e.g. from the invoice page):
// the link is dropped, the finalised invoice and its lines are
// never touched, and the cashier continues on a fresh cart.
func posCartFinalisedError() error {
	return validationErrorf("سلة الوردية كانت فاتورة اتقفلت بره نقطة البيع — فكينا ربطها بالوردية وبنودها زي ما هي، كمّل على سلة جديدة")
}

// posShiftCartTx re-reads a shift's status + linked cart invoice
// (and that invoice's status, "" when none is linked or it is gone)
// inside the caller's transaction, so clear/checkout/close/add-line
// decide on the state the transaction will actually write against —
// never on a pre-transaction read a concurrent finalise/close can
// invalidate.
func posShiftCartTx(ctx context.Context, tx *sql.Tx, shiftID int64) (status string, draftID int64, invoiceStatus string, err error) {
	err = tx.QueryRowContext(ctx,
		`SELECT sh.status, COALESCE(sh.draft_invoice_id, 0), COALESCE(i.status, '')
		   FROM pos_shifts sh
		   LEFT JOIN invoices i ON i.id = sh.draft_invoice_id
		  WHERE sh.id = ?`, shiftID).Scan(&status, &draftID, &invoiceStatus)
	if err != nil {
		return "", 0, "", fmt.Errorf("re-read pos shift cart: %w", err)
	}
	return status, draftID, invoiceStatus, nil
}

// posUnlinkCartTx drops the shift->cart link (only that exact link)
// inside the caller's transaction. It never deletes the invoice or
// its lines.
func posUnlinkCartTx(ctx context.Context, tx *sql.Tx, shiftID, draftID int64) error {
	if _, err := tx.ExecContext(ctx,
		`UPDATE pos_shifts SET draft_invoice_id = NULL WHERE id = ? AND draft_invoice_id = ?`,
		shiftID, draftID); err != nil {
		return fmt.Errorf("unlink pos cart: %w", err)
	}
	return nil
}

// posInsertCartLineTx inserts one cart line inside tx, guarded by a
// single statement: the shift must still be open, still linked to
// this invoice, and the invoice still a draft. A concurrent close /
// clear / external finalise makes it affect zero rows (clean
// refusal) instead of landing a line where it no longer belongs.
func posInsertCartLineTx(ctx context.Context, tx *sql.Tx, shiftID, draftID, branchID int64, label string, qty int, unitPrice money.Piaster, pricingJSON string) (bool, error) {
	if unitPrice > 0 && int64(qty) > math.MaxInt64/int64(unitPrice) {
		return false, validationErrorf("إجمالي البند أكبر من الحد المسموح")
	}
	res, err := tx.ExecContext(ctx,
		`INSERT INTO invoice_lines (invoice_id, label, qty, unit_price, line_total, pricing_json, branch_id)
		 SELECT ?, ?, ?, ?, ?, ?, ?
		  WHERE EXISTS (SELECT 1 FROM pos_shifts sh
		                 JOIN invoices i ON i.id = sh.draft_invoice_id
		                WHERE sh.id = ? AND sh.draft_invoice_id = ?
		                  AND sh.status = 'open' AND i.status = 'draft')`,
		draftID, label, qty, int64(unitPrice), int64(qty)*int64(unitPrice), pricingJSON, branchID,
		shiftID, draftID)
	if err != nil {
		return false, fmt.Errorf("insert pos cart line: %w", err)
	}
	affected, err := res.RowsAffected()
	return affected > 0, err
}

// POSAddLine adds one line to the shift's cart, creating the draft
// invoice on first use (CreateDraft, so the invoices/month limit
// applies exactly like the work-order flow). Product prices are read
// from the DB; an area product prices width x height x price/m² x qty
// through pricing.OutdoorCost as ONE line of that total. The link +
// line insert are one guarded transaction: a cart finalised outside
// POS is unlinked with a validation message (its lines untouched),
// and a shift closed under the add refuses cleanly — never a line
// on a finalised invoice, never a 500.
func (s *Store) POSAddLine(ctx context.Context, shiftPublicID string, sc BranchScope, in POSLineInput, actorID int64) error {
	sh, err := s.posOpenShift(ctx, shiftPublicID, sc)
	if err != nil {
		return err
	}
	if in.Qty <= 0 {
		return validationErrorf("الكمية لازم تكون أكبر من صفر")
	}
	label, qty, unitPrice, pricingJSON, err := s.posResolveLine(ctx, sh, in)
	if err != nil {
		return err
	}
	// Two attempts: a concurrent add/clear can move the cart between
	// the read and the guarded write; the second attempt re-reads
	// and lands on the cart that won.
	for attempt := 0; attempt < 2; attempt++ {
		fresh, err := s.POSShiftByPublicID(ctx, shiftPublicID, sc)
		if err != nil {
			return err
		}
		if fresh.Status != POSShiftOpen {
			return validationErrorf("الوردية دي مقفولة — افتح وردية جديدة")
		}
		if fresh.DraftInvoiceID == 0 {
			draft, err := s.CreateDraft(ctx, actorID, sh.BranchID)
			if err != nil {
				return err // includes the invoices/month limit error
			}
			tx, err := s.db.BeginTx(ctx, nil)
			if err != nil {
				return fmt.Errorf("begin pos add line: %w", err)
			}
			res, err := tx.ExecContext(ctx,
				`UPDATE pos_shifts SET draft_invoice_id = ? WHERE id = ? AND status = 'open' AND draft_invoice_id IS NULL`,
				draft.ID, sh.ID)
			if err != nil {
				tx.Rollback()
				return fmt.Errorf("link pos cart draft: %w", err)
			}
			if affected, _ := res.RowsAffected(); affected == 0 {
				// A concurrent add linked its own cart (or the
				// shift closed): drop the orphan draft and retry
				// against the fresh state.
				tx.Rollback()
				_, _ = s.db.ExecContext(ctx, `DELETE FROM invoices WHERE id = ? AND status = 'draft'`, draft.ID)
				continue
			}
			inserted, err := posInsertCartLineTx(ctx, tx, sh.ID, draft.ID, sh.BranchID, label, qty, unitPrice, pricingJSON)
			if err != nil {
				tx.Rollback()
				return err
			}
			if !inserted {
				tx.Rollback()
				_, _ = s.db.ExecContext(ctx, `DELETE FROM invoices WHERE id = ? AND status = 'draft'`, draft.ID)
				return validationErrorf("السلة اتغيرت أثناء الإضافة — حاول تاني")
			}
			if err := tx.Commit(); err != nil {
				return fmt.Errorf("commit pos add line: %w", err)
			}
			return nil
		}
		tx, err := s.db.BeginTx(ctx, nil)
		if err != nil {
			return fmt.Errorf("begin pos add line: %w", err)
		}
		status, draftID, invoiceStatus, err := posShiftCartTx(ctx, tx, sh.ID)
		if err != nil {
			tx.Rollback()
			return err
		}
		if status != POSShiftOpen {
			tx.Rollback()
			return validationErrorf("الوردية دي مقفولة — افتح وردية جديدة")
		}
		if draftID == 0 {
			tx.Rollback() // cleared concurrently; retry creates a cart
			continue
		}
		if invoiceStatus != InvoiceStatusDraft {
			if err := posUnlinkCartTx(ctx, tx, sh.ID, draftID); err != nil {
				tx.Rollback()
				return err
			}
			if err := tx.Commit(); err != nil {
				return fmt.Errorf("commit pos cart unlink: %w", err)
			}
			return posCartFinalisedError()
		}
		inserted, err := posInsertCartLineTx(ctx, tx, sh.ID, draftID, sh.BranchID, label, qty, unitPrice, pricingJSON)
		if err != nil {
			tx.Rollback()
			return err
		}
		if !inserted {
			tx.Rollback()
			return validationErrorf("السلة اتغيرت أثناء الإضافة — حاول تاني")
		}
		if err := tx.Commit(); err != nil {
			return fmt.Errorf("commit pos add line: %w", err)
		}
		return nil
	}
	return validationErrorf("السلة اتغيرت أثناء الإضافة — حاول تاني")
}

// posResolveLine turns a line request into (label, qty, unit price,
// pricing_json) with the price always from the DB except custom lines.
// Catalog prices resolve at the price level (EgyPrint item 3): the
// cart invoice's linked customer wins, else the requested level,
// else retail — the form never carries a catalog price.
func (s *Store) posResolveLine(ctx context.Context, sh POSShift, in POSLineInput) (string, int, money.Piaster, string, error) {
	if strings.TrimSpace(in.ProductPublicID) == "" {
		label := strings.TrimSpace(in.CustomLabel)
		if label == "" {
			return "", 0, 0, "", validationErrorf("اسم البند المخصص مطلوب")
		}
		if in.CustomUnitPrice < 0 {
			return "", 0, 0, "", validationErrorf("سعر البند ما ينفعش يكون بالسالب")
		}
		return label, in.Qty, in.CustomUnitPrice, `{"pos":"custom"}`, nil
	}
	if !ValidPriceLevel(in.PriceLevel) {
		return "", 0, 0, "", validationErrorf("مستوى السعر مش معروف")
	}
	level := in.PriceLevel
	if sh.DraftInvoiceID > 0 {
		var customerID sql.NullInt64
		if err := s.db.QueryRowContext(ctx,
			`SELECT customer_id FROM invoices WHERE id = ?`, sh.DraftInvoiceID,
		).Scan(&customerID); err == nil && customerID.Int64 > 0 {
			level = s.CustomerPriceLevel(ctx, customerID.Int64)
		}
	}
	if level == "" {
		level = PriceLevelRetail
	}
	resolved, err := s.ResolveCatalogPrice(ctx, in.Source, in.ProductPublicID, level, sh.BranchID)
	if err != nil {
		return "", 0, 0, "", err
	}
	switch resolved.Kind {
	case POSProductArea:
		if !(in.WidthM > 0) || !(in.HeightM > 0) {
			return "", 0, 0, "", validationErrorf("اكتب العرض والطول بالمتر للمنتج ده")
		}
		total, err := pricing.AreaCost(in.WidthM*100, in.HeightM*100, resolved.Price, in.Qty, resolved.MinAreaM2)
		if err != nil {
			return "", 0, 0, "", validationErrorf("المقاس أو السعر أكبر من الحد المسموح")
		}
		label := fmt.Sprintf("%s (%g×%g م × %d)", resolved.Name, in.WidthM, in.HeightM, in.Qty)
		// product_source/product_public_id link the catalog row for
		// BOM consumption (EgyPrint item 4), like sized lines.
		record := fmt.Sprintf(`{"pos":"area","width_m":%g,"height_m":%g,"qty":%d,"price_per_sqm_piasters":%d,"price_level":%q,"min_area_m2":%g,"product_source":%q,"product_public_id":%q}`,
			in.WidthM, in.HeightM, in.Qty, int64(resolved.Price), level, resolved.MinAreaM2, in.Source, in.ProductPublicID)
		// One line of the computed total; real qty in the label
		// + pricing_json (the Task 16 storage convention).
		return label, 1, total, record, nil
	case POSProductLinear:
		if !(in.WidthM > 0) {
			return "", 0, 0, "", validationErrorf("اكتب الطول بالمتر للمنتج ده")
		}
		total, err := pricing.LinearCost(in.WidthM*100, resolved.Price, in.Qty)
		if err != nil {
			return "", 0, 0, "", validationErrorf("المقاس أو السعر أكبر من الحد المسموح")
		}
		label := fmt.Sprintf("%s (%g م طولي × %d)", resolved.Name, in.WidthM, in.Qty)
		record := fmt.Sprintf(`{"pos":"linear","length_m":%g,"qty":%d,"price_per_linear_m_piasters":%d,"price_level":%q,"product_source":%q,"product_public_id":%q}`,
			in.WidthM, in.Qty, int64(resolved.Price), level, in.Source, in.ProductPublicID)
		return label, 1, total, record, nil
	default:
		record := fmt.Sprintf(`{"pos":%q,"price_level":%q,"qty":%d,"product_source":%q,"product_public_id":%q}`, in.Source, level, in.Qty, in.Source, in.ProductPublicID)
		return resolved.Name, in.Qty, resolved.Price, record, nil
	}
}

// POSCart returns the shift cart's lines and server-computed totals
// (empty cart = no lines, zero totals).
func (s *Store) POSCart(ctx context.Context, shiftPublicID string, sc BranchScope) ([]POSCartLine, Totals, error) {
	sh, err := s.POSShiftByPublicID(ctx, shiftPublicID, sc)
	if err != nil {
		return nil, Totals{}, err
	}
	if sh.DraftInvoiceID == 0 {
		return nil, Totals{}, nil
	}
	// A cart invoice finalised outside POS is no longer the cart:
	// show an empty cart, not its lines, until an action unlinks it.
	var status string
	err = s.db.QueryRowContext(ctx,
		`SELECT status FROM invoices WHERE id = ?`, sh.DraftInvoiceID).Scan(&status)
	if errors.Is(err, sql.ErrNoRows) || (err == nil && status != InvoiceStatusDraft) {
		return nil, Totals{}, nil
	}
	if err != nil {
		return nil, Totals{}, fmt.Errorf("read pos cart invoice: %w", err)
	}
	rows, err := s.db.QueryContext(ctx,
		`SELECT label, qty, unit_price FROM invoice_lines WHERE invoice_id = ? ORDER BY id`,
		sh.DraftInvoiceID)
	if err != nil {
		return nil, Totals{}, fmt.Errorf("list pos cart lines: %w", err)
	}
	defer rows.Close()
	var lines []POSCartLine
	for rows.Next() {
		var line POSCartLine
		var unit int64
		if err := rows.Scan(&line.Label, &line.Qty, &unit); err != nil {
			return nil, Totals{}, fmt.Errorf("scan pos cart line: %w", err)
		}
		line.UnitPrice = money.Piaster(unit)
		line.Total = money.Piaster(int64(line.Qty) * unit)
		lines = append(lines, line)
	}
	if err := rows.Err(); err != nil {
		return nil, Totals{}, fmt.Errorf("list pos cart lines: %w", err)
	}
	totals, err := s.InvoiceTotalsDetailed(ctx, sh.DraftInvoiceID)
	return lines, totals, err
}

// POSCartCustomer is the customer linked to a shift's cart (zero ID
// = walk-in / no cart yet), with the price level that drives grid
// preview and line pricing.
type POSCartCustomer struct {
	ID         int64
	Name       string
	PriceLevel string
}

// POSCartCustomer reads the cart's linked customer under sc. Only
// a draft cart counts: an invoice finalised outside POS keeps its
// customer on the invoice, but the shift reads as walk-in/retail
// instead of showing the old customer and level until an action
// unlinks it.
func (s *Store) POSCartCustomer(ctx context.Context, shiftPublicID string, sc BranchScope) (POSCartCustomer, error) {
	sh, err := s.POSShiftByPublicID(ctx, shiftPublicID, sc)
	if err != nil {
		return POSCartCustomer{}, err
	}
	if sh.DraftInvoiceID == 0 {
		return POSCartCustomer{PriceLevel: PriceLevelRetail}, nil
	}
	var cust POSCartCustomer
	err = s.db.QueryRowContext(ctx,
		`SELECT c.id, c.name, c.price_level FROM invoices i
		 JOIN customers c ON c.id = i.customer_id
		 WHERE i.id = ? AND i.status = 'draft'`,
		sh.DraftInvoiceID).Scan(&cust.ID, &cust.Name, &cust.PriceLevel)
	if errors.Is(err, sql.ErrNoRows) {
		return POSCartCustomer{PriceLevel: PriceLevelRetail}, nil
	}
	if err != nil {
		return POSCartCustomer{}, fmt.Errorf("read pos cart customer: %w", err)
	}
	if !ValidPriceLevel(cust.PriceLevel) || cust.PriceLevel == "" {
		cust.PriceLevel = PriceLevelRetail
	}
	return cust, nil
}

// POSSetCartCustomer links the shift's cart to a customer (0 =
// walk-in, clears the link), creating the cart draft on first link
// so the customer can be picked before any line — the work-order
// picker precedent; an empty linked draft is discarded by clear /
// shift close, and a walk-in pick on an empty cart creates nothing.
// Customer existence is checked before any draft creation, so a
// refused pick burns no invoices/month slot. The write itself is
// SetInvoiceCustomer (draft lock + activity entry); lines already
// in the cart keep their stored prices — only new lines price at
// the newly linked customer's level.
func (s *Store) POSSetCartCustomer(ctx context.Context, shiftPublicID string, sc BranchScope, customerID, actorID int64) error {
	sh, err := s.posOpenShift(ctx, shiftPublicID, sc)
	if err != nil {
		return err
	}
	if customerID < 0 {
		return ErrInvoiceCustomerNotFound
	}
	if customerID > 0 {
		var exists int
		if err := s.db.QueryRowContext(ctx,
			`SELECT COUNT(*) FROM customers WHERE id = ?`, customerID).Scan(&exists); err != nil {
			return fmt.Errorf("look up pos cart customer: %w", err)
		}
		if exists == 0 {
			return ErrInvoiceCustomerNotFound
		}
	}
	// Attempts like POSAddLine: a concurrent add/clear can move the
	// cart between the read and the guarded write, and unlinking an
	// externally-finalised cart spends one attempt before the pick
	// applies to the fresh cart.
	for attempt := 0; attempt < 3; attempt++ {
		fresh, err := s.POSShiftByPublicID(ctx, shiftPublicID, sc)
		if err != nil {
			return err
		}
		if fresh.Status != POSShiftOpen {
			return validationErrorf("الوردية دي مقفولة — افتح وردية جديدة")
		}
		if fresh.DraftInvoiceID == 0 {
			if customerID == 0 {
				return nil // walk-in already; nothing to clear
			}
			draft, err := s.CreateDraft(ctx, actorID, sh.BranchID)
			if err != nil {
				return err // includes the invoices/month limit error
			}
			res, err := s.db.ExecContext(ctx,
				`UPDATE pos_shifts SET draft_invoice_id = ? WHERE id = ? AND status = 'open' AND draft_invoice_id IS NULL`,
				draft.ID, sh.ID)
			if err != nil {
				_, _ = s.db.ExecContext(ctx, `DELETE FROM invoices WHERE id = ? AND status = 'draft'`, draft.ID)
				return fmt.Errorf("link pos cart draft: %w", err)
			}
			if affected, _ := res.RowsAffected(); affected == 0 {
				_, _ = s.db.ExecContext(ctx, `DELETE FROM invoices WHERE id = ? AND status = 'draft'`, draft.ID)
				continue
			}
			return s.SetInvoiceCustomer(ctx, draft.ID, customerID, actorID)
		}
		// Existing cart finalised outside POS: unlink it (invoice
		// and lines untouched) and retry, so the pick applies to a
		// fresh cart in this same request — unlike clear/checkout,
		// a customer pick has nothing priced against the old cart,
		// so refusing 422 after unlinking only forced a re-pick.
		var status string
		err = s.db.QueryRowContext(ctx,
			`SELECT status FROM invoices WHERE id = ?`, fresh.DraftInvoiceID).Scan(&status)
		if errors.Is(err, sql.ErrNoRows) {
			continue // cart vanished concurrently; retry fresh
		}
		if err != nil {
			return fmt.Errorf("read pos cart invoice: %w", err)
		}
		if status != InvoiceStatusDraft {
			tx, err := s.db.BeginTx(ctx, nil)
			if err != nil {
				return fmt.Errorf("begin pos cart unlink: %w", err)
			}
			if err := posUnlinkCartTx(ctx, tx, sh.ID, fresh.DraftInvoiceID); err != nil {
				tx.Rollback()
				return err
			}
			if err := tx.Commit(); err != nil {
				return fmt.Errorf("commit pos cart unlink: %w", err)
			}
			continue
		}
		return s.SetInvoiceCustomer(ctx, fresh.DraftInvoiceID, customerID, actorID)
	}
	return validationErrorf("السلة اتغيرت أثناء اختيار العميل — حاول تاني")
}

// POSClearCart discards the shift's cart draft (lines + invoice), so
// an abandoned cart neither blocks closing nor eats the month limit.
// A cart whose invoice was finalised outside POS is NOT discarded:
// it is unlinked, its lines stay intact, and the caller gets a
// validation message saying so. The lines delete itself is guarded
// to draft invoices only, inside the same transaction that re-read
// the shift — a finalise racing the clear can never lose lines.
func (s *Store) POSClearCart(ctx context.Context, shiftPublicID string, sc BranchScope, actorID int64) error {
	sh, err := s.posOpenShift(ctx, shiftPublicID, sc)
	if err != nil {
		return err
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("begin clear pos cart: %w", err)
	}
	defer tx.Rollback()
	status, draftID, invoiceStatus, err := posShiftCartTx(ctx, tx, sh.ID)
	if err != nil {
		return err
	}
	if status != POSShiftOpen {
		return validationErrorf("الوردية دي مقفولة — افتح وردية جديدة")
	}
	if draftID == 0 {
		return nil
	}
	if invoiceStatus != InvoiceStatusDraft {
		if err := posUnlinkCartTx(ctx, tx, sh.ID, draftID); err != nil {
			return err
		}
		if err := tx.Commit(); err != nil {
			return fmt.Errorf("commit pos cart unlink: %w", err)
		}
		return posCartFinalisedError()
	}
	if err := posUnlinkCartTx(ctx, tx, sh.ID, draftID); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx,
		`DELETE FROM invoice_lines WHERE invoice_id = ?
		   AND EXISTS (SELECT 1 FROM invoices WHERE id = ? AND status = 'draft')`,
		draftID, draftID); err != nil {
		return fmt.Errorf("delete pos cart lines: %w", err)
	}
	if _, err := tx.ExecContext(ctx,
		`DELETE FROM invoices WHERE id = ? AND status = 'draft'`, draftID); err != nil {
		return fmt.Errorf("delete pos cart draft: %w", err)
	}
	return tx.Commit()
}

// posFee computes the checkout surcharge for a method fee in basis
// points. Semantics, pinned by test: the surcharge on top of the
// VAT-inclusive sale total is feeBps of that total, rounded half-up
// to whole piasters exactly (money.RoundHalfUp — a 115-piaster total
// at 2.5% owes 3, grand 118). It is stored on the invoice itself
// (invoices.fee_amount), never grossed up into a line: an integer
// line through discount+VAT jumps the surcharge in steps (2 -> 4 on
// that total), so the exact fee was unreachable and ties rounded the
// customer down. Returns the surcharge (what pos_sales.fee_amount
// stores) and the final totals.
func posFee(gross money.Piaster, discountPct, feeBps, vatBps int) (surcharge money.Piaster, totals Totals) {
	before := TotalsForVAT(gross, discountPct, vatBps)
	if feeBps <= 0 || before.Grand <= 0 {
		return 0, before
	}
	surcharge = money.Piaster(money.RoundHalfUp(int64(before.Grand)*int64(feeBps), 10000))
	return surcharge, TotalsWithFeeVAT(gross, discountPct, surcharge, vatBps)
}

// POSCheckout sells the shift's cart: in ONE transaction it stores
// the method fee on the invoice (when fee > 0), finalises it (finaliseTx:
// number + work order + activity), records the full payment
// (recordPaymentTx: payment row + treasury movement), links the
// pos_sales row and clears the cart. Tendered 0 means exact; a
// tendered amount below the grand total refuses before anything is
// stored, and the change is returned for the cashier.
func (s *Store) POSCheckout(ctx context.Context, shiftPublicID string, sc BranchScope, methodPublicID string, tendered money.Piaster, actorID int64) (POSSale, money.Piaster, error) {
	return s.posCheckout(ctx, shiftPublicID, sc, methodPublicID, tendered, "", "", actorID)
}

// POSCheckoutDetails is POSCheckout plus the two checkout fields
// from the EgyPrint audit: an optional installation date
// (YYYY-MM-DD, "" = none) stamped on the sale's work order
// (orders.installation_date for the installation calendar, and
// orders.due_date as the promised date) and an optional sale
// statement/caption (بيان, invoices.caption, max 80 characters,
// whitespace collapsed). Both land in the checkout transaction —
// a bad date or an over-long statement refuses the whole sale
// before anything is stored, never a sold invoice with lost fields.
func (s *Store) POSCheckoutDetails(ctx context.Context, shiftPublicID string, sc BranchScope, methodPublicID string, tendered money.Piaster, installationDate, caption string, actorID int64) (POSSale, money.Piaster, error) {
	return s.posCheckout(ctx, shiftPublicID, sc, methodPublicID, tendered,
		strings.TrimSpace(installationDate), strings.Join(strings.Fields(caption), " "), actorID)
}

func (s *Store) posCheckout(ctx context.Context, shiftPublicID string, sc BranchScope, methodPublicID string, tendered money.Piaster, installationDate, caption string, actorID int64) (POSSale, money.Piaster, error) {
	if installationDate != "" {
		if _, err := time.Parse("2006-01-02", installationDate); err != nil {
			return POSSale{}, 0, validationErrorf("تاريخ التركيب لازم يكون بصيغة سنة-شهر-يوم")
		}
	}
	if len([]rune(caption)) > 80 {
		return POSSale{}, 0, validationErrorf("البيان لازم يكون 80 حرف أو أقل")
	}
	sh, err := s.posOpenShift(ctx, shiftPublicID, sc)
	if err != nil {
		return POSSale{}, 0, err
	}
	if sh.DraftInvoiceID == 0 {
		return POSSale{}, 0, validationErrorf("السلة فاضية — ضيف بند واحد على الأقل")
	}
	var method POSPaymentMethod
	err = s.db.QueryRowContext(ctx,
		`SELECT id, public_id, name, kind, fee_bps, COALESCE(wallet_id, 0), branch_id
		 FROM pos_payment_methods WHERE public_id = ? AND active = 1`,
		methodPublicID).Scan(&method.ID, &method.PublicID, &method.Name, &method.Kind,
		&method.FeeBps, &method.WalletID, &method.BranchID)
	if errors.Is(err, sql.ErrNoRows) || (err == nil && method.BranchID != sh.BranchID) {
		return POSSale{}, 0, ErrPOSNotFound
	}
	if err != nil {
		return POSSale{}, 0, fmt.Errorf("pos method lookup: %w", err)
	}

	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return POSSale{}, 0, fmt.Errorf("begin pos checkout: %w", err)
	}
	defer tx.Rollback()

	// Re-read the cart inside the transaction (BEGIN IMMEDIATE: no
	// concurrent writer can move it) and compute totals from stored
	// lines only.
	status, draftID, invoiceStatus, err := posShiftCartTx(ctx, tx, sh.ID)
	if err != nil {
		return POSSale{}, 0, err
	}
	if status != POSShiftOpen || draftID == 0 {
		return POSSale{}, 0, validationErrorf("السلة فاضية أو الوردية اتقفلت")
	}
	if invoiceStatus != InvoiceStatusDraft {
		// Finalised outside POS: unlink it (lines intact), sell
		// nothing, and say so — never finalise it a second time.
		if err := posUnlinkCartTx(ctx, tx, sh.ID, draftID); err != nil {
			return POSSale{}, 0, err
		}
		if err := tx.Commit(); err != nil {
			return POSSale{}, 0, fmt.Errorf("commit pos cart unlink: %w", err)
		}
		return POSSale{}, 0, posCartFinalisedError()
	}
	// The sale must land in the treasury (Instinct v0.6.0): a method
	// with no wallet, or a wallet that no longer sits in the shift's
	// branch, REFUSES the sale before anything is stored — the
	// warning banner alone let money vanish from the treasury.
	// Checked inside the transaction so a concurrent unlink/move
	// cannot slip past. The cart stays intact for a retry after
	// linking (إعدادات نقطة البيع).
	var walletBranch sql.NullInt64
	var freshWalletID sql.NullInt64
	var freshActive int
	var freshMethodKind string
	var walletKind sql.NullString
	err = tx.QueryRowContext(ctx,
		`SELECT m.wallet_id, m.active, m.kind, w.branch_id, w.kind FROM pos_payment_methods m
		 LEFT JOIN wallets w ON w.id = m.wallet_id WHERE m.id = ?`,
		method.ID).Scan(&freshWalletID, &freshActive, &freshMethodKind, &walletBranch, &walletKind)
	if err != nil {
		return POSSale{}, 0, fmt.Errorf("pos method wallet check: %w", err)
	}
	// Use the in-transaction wallet, never the pre-transaction read:
	// a relink between the two must move the money to the wallet
	// that was just validated, not the stale one.
	method.WalletID = freshWalletID.Int64
	if freshActive != 1 || !walletBranch.Valid || walletBranch.Int64 != sh.BranchID {
		return POSSale{}, 0, validationErrorf(
			"وسيلة الدفع «%s» مش مربوطة بخزنة في الفرع ده — اربطها بخزنة من إعدادات نقطة البيع الأول، والبيع ما اتسجلش", method.Name)
	}
	// A cash method pointing at a bank wallet (pre-fix auto-link,
	// migration 078) must not silently keep selling into the bank:
	// refuse until the owner explicitly re-links it to a cash
	// drawer in POS settings. Old movements stay where they are.
	if freshMethodKind == POSMethodCash && walletKind.String != "cash" {
		return POSSale{}, 0, validationErrorf(
			"وسيلة الدفع «%s» مربوطة بمحفظة بنكية مش خزنة كاش — اربطها بخزنة كاش من إعدادات نقطة البيع الأول، والبيع ما اتسجلش", method.Name)
	}

	var gross int64
	var lineCount int
	if err := tx.QueryRowContext(ctx,
		`SELECT COALESCE(SUM(qty * unit_price), 0), COUNT(*) FROM invoice_lines WHERE invoice_id = ?`,
		draftID).Scan(&gross, &lineCount); err != nil {
		return POSSale{}, 0, fmt.Errorf("sum pos cart: %w", err)
	}
	if lineCount == 0 {
		return POSSale{}, 0, validationErrorf("السلة فاضية — ضيف بند واحد على الأقل")
	}
	var discountPct, vatBps int
	var currencyCode string
	if err := tx.QueryRowContext(ctx,
		`SELECT discount_pct, vat_bps, currency_code FROM invoices WHERE id = ?`, draftID).Scan(&discountPct, &vatBps, &currencyCode); err != nil {
		return POSSale{}, 0, fmt.Errorf("read pos cart discount: %w", err)
	}
	if currencyCode != "" {
		// POS is base-currency only (tendered, pos_sales, shift
		// totals): SetInvoiceCurrency already refuses cart drafts,
		// this guards a currency set before the draft was linked.
		return POSSale{}, 0, validationErrorf("سلة نقطة البيع بالعملة الأساسية بس — الفاتورة دي بعملة %s، امسح السلة وابدأ من جديد", currencyCode)
	}
	beforeFee := TotalsForVAT(money.Piaster(gross), discountPct, vatBps)
	if beforeFee.Grand <= 0 {
		// Free lines / 100% discount: a clean refusal that stores
		// nothing (a zero payment would trip the payments CHECK).
		return POSSale{}, 0, validationErrorf("إجمالي السلة صفر — ضيف بند بسعر أو امسح السلة، مفيش بيع بمبلغ صفر")
	}
	fee, totals := posFee(money.Piaster(gross), discountPct, method.FeeBps, vatBps)
	if tendered > 0 && tendered < totals.Grand {
		return POSSale{}, 0, validationErrorf("المبلغ المستلم أقل من الإجمالي %s جنيه", totals.Grand.String())
	}
	if method.Kind != POSMethodCash && tendered > totals.Grand {
		return POSSale{}, 0, validationErrorf("الباقي للكاش بس — وسيلة الدفع دي بتتخصم بالإجمالي بالظبط")
	}
	if fee > 0 {
		// The exact surcharge lives on the invoice (migration 042),
		// set while it is still the cart draft, in this transaction:
		// finalise locks it with the lines, and every grand-total
		// reader adds it back (Totals.Fee / invoiceGrandExpr).
		res, err := tx.ExecContext(ctx,
			`UPDATE invoices SET fee_amount = ? WHERE id = ? AND status = 'draft'`,
			int64(fee), draftID)
		if err != nil {
			return POSSale{}, 0, fmt.Errorf("store pos fee: %w", err)
		}
		if n, err := res.RowsAffected(); err != nil || n != 1 {
			return POSSale{}, 0, fmt.Errorf("store pos fee: %d rows, err %v", n, err)
		}
	}

	inv, err := s.finaliseTx(ctx, tx, draftID, actorID)
	if err != nil {
		return POSSale{}, 0, err
	}
	if caption != "" {
		if _, err := tx.ExecContext(ctx,
			`UPDATE invoices SET caption = ? WHERE id = ?`, caption, inv.ID); err != nil {
			return POSSale{}, 0, fmt.Errorf("store pos caption: %w", err)
		}
	}
	if installationDate != "" {
		// finaliseTx created (or already had) the work order for
		// this invoice; stamp the installation/promised date on it
		// here so the sale and its calendar entry commit together.
		res, err := tx.ExecContext(ctx,
			`UPDATE orders SET installation_date = ?, due_date = ? WHERE invoice_id = ?`,
			installationDate, installationDate, inv.ID)
		if err != nil {
			return POSSale{}, 0, fmt.Errorf("set pos installation date: %w", err)
		}
		if n, err := res.RowsAffected(); err != nil || n != 1 {
			return POSSale{}, 0, fmt.Errorf("set pos installation date: %d rows, err %v", n, err)
		}
	}
	paymentMethod := method.Kind
	if paymentMethod == POSMethodTransfer {
		paymentMethod = PaymentMethodBank
	}
	paymentPublicID, err := newPublicID()
	if err != nil {
		return POSSale{}, 0, fmt.Errorf("generate pos payment public id: %w", err)
	}
	var walletArg any
	if method.WalletID > 0 {
		walletArg = method.WalletID
	}
	if _, _, err := s.recordPaymentTx(ctx, tx, RecordPaymentInput{
		InvoiceID: inv.ID, Amount: totals.Grand, Method: paymentMethod,
		WalletID: method.WalletID, ActorID: actorID,
	}, paymentPublicID, isoCutoff(time.Now()), walletArg); err != nil {
		return POSSale{}, 0, err
	}

	salePublicID, err := newPublicID()
	if err != nil {
		return POSSale{}, 0, fmt.Errorf("generate pos sale public id: %w", err)
	}
	res, err := tx.ExecContext(ctx,
		`INSERT INTO pos_sales (public_id, shift_id, invoice_id, payment_method_id, method_kind, kind, amount, fee_amount, branch_id, created_by)
		 VALUES (?, ?, ?, ?, ?, 'sale', ?, ?, ?, ?)`,
		salePublicID, sh.ID, inv.ID, method.ID, method.Kind,
		int64(totals.Grand), int64(fee), sh.BranchID, actorID)
	if err != nil {
		return POSSale{}, 0, fmt.Errorf("insert pos sale: %w", err)
	}
	saleID, _ := res.LastInsertId()
	if _, err := tx.ExecContext(ctx,
		`UPDATE pos_shifts SET draft_invoice_id = NULL WHERE id = ?`, sh.ID); err != nil {
		return POSSale{}, 0, fmt.Errorf("clear pos cart link: %w", err)
	}
	if err := s.logCreateTx(ctx, tx, actorID, "pos.sale", "invoice", inv.PublicID, sh.BranchID); err != nil {
		return POSSale{}, 0, err
	}
	if err := tx.Commit(); err != nil {
		return POSSale{}, 0, fmt.Errorf("commit pos checkout: %w", err)
	}
	change := money.Piaster(0)
	if tendered > totals.Grand {
		change = tendered - totals.Grand
	}
	return POSSale{
		ID: saleID, PublicID: salePublicID, ShiftID: sh.ID, InvoiceID: inv.ID,
		InvoiceNumber: inv.Number, MethodKind: method.Kind, MethodName: method.Name,
		Kind: POSSaleSale, Amount: totals.Grand, FeeAmount: fee,
		BranchID: sh.BranchID, CreatedBy: actorID,
	}, change, nil
}

// posSaleCols is the shared pos_sales projection (sale rows carry
// how much was already refunded against them).
const posSaleCols = `ps.id, ps.public_id, ps.shift_id, ps.invoice_id, COALESCE(i.number, ''),
		        ps.method_kind, COALESCE(m.name, ''), COALESCE(i.caption, ''), ps.kind, ps.amount, ps.fee_amount,
		        COALESCE((SELECT SUM(r.amount) FROM pos_sales r WHERE r.refund_of_id = ps.id), 0),
		        ps.branch_id, ps.created_by, ps.created_at`

func scanPOSSales(rows *sql.Rows) ([]POSSale, error) {
	defer rows.Close()
	var out []POSSale
	for rows.Next() {
		var sale POSSale
		var amount, fee, refunded int64
		if err := rows.Scan(&sale.ID, &sale.PublicID, &sale.ShiftID, &sale.InvoiceID,
			&sale.InvoiceNumber, &sale.MethodKind, &sale.MethodName, &sale.Caption, &sale.Kind,
			&amount, &fee, &refunded, &sale.BranchID, &sale.CreatedBy, &sale.CreatedAt); err != nil {
			return nil, fmt.Errorf("scan pos sale: %w", err)
		}
		sale.Amount, sale.FeeAmount, sale.Refunded =
			money.Piaster(amount), money.Piaster(fee), money.Piaster(refunded)
		out = append(out, sale)
	}
	return out, rows.Err()
}

// ListPOSSales returns a shift's sales and refunds in order, sale
// rows carrying how much was already refunded against them.
func (s *Store) ListPOSSales(ctx context.Context, shiftPublicID string, sc BranchScope) ([]POSSale, error) {
	sh, err := s.POSShiftByPublicID(ctx, shiftPublicID, sc)
	if err != nil {
		return nil, err
	}
	rows, err := s.db.QueryContext(ctx,
		`SELECT `+posSaleCols+`
		 FROM pos_sales ps
		 JOIN invoices i ON i.id = ps.invoice_id
		 LEFT JOIN pos_payment_methods m ON m.id = ps.payment_method_id
		 WHERE ps.shift_id = ? ORDER BY ps.id`, sh.ID)
	if err != nil {
		return nil, fmt.Errorf("list pos sales: %w", err)
	}
	return scanPOSSales(rows)
}

// ListPOSRefundableSales returns the sales a refund from the given
// open shift may still draw on: every sale of the shift's branch —
// this shift's and earlier shifts' alike — with an un-refunded
// remainder, newest first, capped at limit. q optionally narrows by
// invoice number. The branch is the shift's own (resolved under sc,
// so a foreign shift is not found), matching POSRefund, which
// refuses a sale from any other branch and records the refund
// against the current shift.
func (s *Store) ListPOSRefundableSales(ctx context.Context, shiftPublicID string, sc BranchScope, q string, limit int) ([]POSSale, error) {
	sh, err := s.posOpenShift(ctx, shiftPublicID, sc)
	if err != nil {
		return nil, err
	}
	if limit <= 0 || limit > 100 {
		limit = 50
	}
	query := `SELECT ` + posSaleCols + `
		 FROM pos_sales ps
		 JOIN invoices i ON i.id = ps.invoice_id
		 LEFT JOIN pos_payment_methods m ON m.id = ps.payment_method_id
		 WHERE ps.branch_id = ? AND ps.kind = 'sale'
		   AND ps.amount > COALESCE((SELECT SUM(r.amount) FROM pos_sales r WHERE r.refund_of_id = ps.id), 0)`
	args := []any{sh.BranchID}
	if q = strings.TrimSpace(q); q != "" {
		query += ` AND i.number LIKE ? ESCAPE '\'`
		args = append(args, "%"+escapeLike(q)+"%")
	}
	rows, err := s.db.QueryContext(ctx, query+" ORDER BY ps.id DESC LIMIT ?", append(args, limit)...)
	if err != nil {
		return nil, fmt.Errorf("list pos refundable sales: %w", err)
	}
	return scanPOSSales(rows)
}

// POSRefund refunds amount (0 = the sale's un-refunded remainder)
// from a POS sale of the same branch into the current open shift:
// a pos_sales refund row + the treasury 'out' movement from the
// method's wallet (when one is set) + activity, in one transaction.
// Refunding beyond the remainder is refused by the guarded insert.
// The invoice stays paid (no credit-note system exists); the refund
// is visible here, in the treasury ledger and in the shift totals.
func (s *Store) POSRefund(ctx context.Context, shiftPublicID, salePublicID string, sc BranchScope, amount money.Piaster, actorID int64) (POSSale, error) {
	sh, err := s.posOpenShift(ctx, shiftPublicID, sc)
	if err != nil {
		return POSSale{}, err
	}
	var orig POSSale
	var origAmount, refunded int64
	var methodID, walletID sql.NullInt64
	err = s.db.QueryRowContext(ctx,
		`SELECT ps.id, ps.public_id, ps.invoice_id, COALESCE(i.number, ''), ps.method_kind,
		        COALESCE(m.name, ''), ps.amount, ps.payment_method_id, m.wallet_id,
		        COALESCE((SELECT SUM(r.amount) FROM pos_sales r WHERE r.refund_of_id = ps.id), 0),
		        ps.branch_id
		 FROM pos_sales ps
		 JOIN invoices i ON i.id = ps.invoice_id
		 LEFT JOIN pos_payment_methods m ON m.id = ps.payment_method_id
		 WHERE ps.public_id = ? AND ps.kind = 'sale'`, salePublicID).
		Scan(&orig.ID, &orig.PublicID, &orig.InvoiceID, &orig.InvoiceNumber, &orig.MethodKind,
			&orig.MethodName, &origAmount, &methodID, &walletID, &refunded, &orig.BranchID)
	if errors.Is(err, sql.ErrNoRows) || (err == nil && orig.BranchID != sh.BranchID) {
		return POSSale{}, ErrPOSNotFound
	}
	if err != nil {
		return POSSale{}, fmt.Errorf("pos sale lookup: %w", err)
	}
	orig.Amount = money.Piaster(origAmount)
	remaining := orig.Amount - money.Piaster(refunded)
	if amount == 0 {
		amount = remaining
	}
	if amount <= 0 || amount > remaining {
		return POSSale{}, validationErrorf("مبلغ الاسترداد لازم يكون أكبر من صفر ومش أكتر من المتبقي %s جنيه", remaining.String())
	}

	publicID, err := newPublicID()
	if err != nil {
		return POSSale{}, fmt.Errorf("generate pos refund public id: %w", err)
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return POSSale{}, fmt.Errorf("begin pos refund: %w", err)
	}
	defer tx.Rollback()
	// Guarded insert: the remainder AND shift-still-open predicates
	// are evaluated by the statement itself inside the transaction,
	// so concurrent refunds cannot over-refund and a shift closed
	// after the pre-check cannot take a refund.
	res, err := tx.ExecContext(ctx,
		`INSERT INTO pos_sales (public_id, shift_id, invoice_id, payment_method_id, method_kind, kind, amount, refund_of_id, branch_id, created_by)
		 SELECT ?, ?, ps.invoice_id, ps.payment_method_id, ps.method_kind, 'refund', ?, ps.id, ?, ?
		   FROM pos_sales ps
		  WHERE ps.id = ? AND ps.kind = 'sale'
		    AND EXISTS (SELECT 1 FROM pos_shifts WHERE id = ? AND status = 'open')
		    AND ? <= ps.amount - COALESCE((SELECT SUM(r.amount) FROM pos_sales r WHERE r.refund_of_id = ps.id), 0)`,
		publicID, sh.ID, int64(amount), sh.BranchID, actorID, orig.ID, sh.ID, int64(amount))
	if err != nil {
		return POSSale{}, fmt.Errorf("insert pos refund: %w", err)
	}
	if affected, _ := res.RowsAffected(); affected == 0 {
		var shiftStatus string
		if err := tx.QueryRowContext(ctx,
			`SELECT status FROM pos_shifts WHERE id = ?`, sh.ID).Scan(&shiftStatus); err == nil &&
			shiftStatus != POSShiftOpen {
			return POSSale{}, validationErrorf("الوردية دي مقفولة — افتح وردية جديدة")
		}
		return POSSale{}, validationErrorf("مبلغ الاسترداد أكبر من المتبقي على العملية دي")
	}
	refundID, _ := res.LastInsertId()
	if walletID.Valid && walletID.Int64 > 0 {
		label := "استرداد نقطة بيع"
		if orig.InvoiceNumber != "" {
			label = "استرداد نقطة بيع — فاتورة رقم " + orig.InvoiceNumber
		}
		if _, err := s.AddMovementTx(ctx, tx, walletID.Int64, Movement{
			Kind: MovementOut, Amount: amount, Label: label, CreatedBy: actorID,
		}); err != nil {
			return POSSale{}, err
		}
	}
	var invPublicID string
	if err := tx.QueryRowContext(ctx,
		`SELECT public_id FROM invoices WHERE id = ?`, orig.InvoiceID).Scan(&invPublicID); err != nil {
		return POSSale{}, fmt.Errorf("pos refund invoice lookup: %w", err)
	}
	if err := s.logCreateTx(ctx, tx, actorID, "pos.refund", "invoice", invPublicID, sh.BranchID); err != nil {
		return POSSale{}, err
	}
	if err := tx.Commit(); err != nil {
		return POSSale{}, fmt.Errorf("commit pos refund: %w", err)
	}
	return POSSale{
		ID: refundID, PublicID: publicID, ShiftID: sh.ID, InvoiceID: orig.InvoiceID,
		InvoiceNumber: orig.InvoiceNumber, MethodKind: orig.MethodKind, MethodName: orig.MethodName,
		Kind: POSSaleRefund, Amount: amount, BranchID: sh.BranchID, CreatedBy: actorID,
	}, nil
}

// posShiftTotalsTx computes expected money per kind from pos_sales:
// sales add, refunds subtract, cash also carries the opening float.
func posShiftTotalsTx(ctx context.Context, q interface {
	QueryContext(context.Context, string, ...any) (*sql.Rows, error)
}, shiftID int64, openingFloat money.Piaster) (POSShiftTotals, error) {
	rows, err := q.QueryContext(ctx,
		`SELECT method_kind, kind, COALESCE(SUM(amount), 0), COUNT(*) FROM pos_sales
		 WHERE shift_id = ? GROUP BY method_kind, kind`, shiftID)
	if err != nil {
		return POSShiftTotals{}, fmt.Errorf("pos shift totals: %w", err)
	}
	defer rows.Close()
	totals := POSShiftTotals{ExpectedCash: openingFloat}
	for rows.Next() {
		var kind, saleKind string
		var sum int64
		var count int
		if err := rows.Scan(&kind, &saleKind, &sum, &count); err != nil {
			return POSShiftTotals{}, fmt.Errorf("scan pos shift totals: %w", err)
		}
		delta := money.Piaster(sum)
		if saleKind == POSSaleRefund {
			delta = -delta
			totals.RefundsCount += count
		} else {
			totals.SalesCount += count
		}
		switch kind {
		case POSMethodCash:
			totals.ExpectedCash += delta
		case POSMethodCard:
			totals.ExpectedCard += delta
		case POSMethodTransfer:
			totals.ExpectedTransfer += delta
		}
	}
	return totals, rows.Err()
}

// POSShiftTotals is the live expected money for a shift (open or
// closed), computed from its pos_sales rows.
func (s *Store) POSShiftTotals(ctx context.Context, shiftPublicID string, sc BranchScope) (POSShiftTotals, error) {
	sh, err := s.POSShiftByPublicID(ctx, shiftPublicID, sc)
	if err != nil {
		return POSShiftTotals{}, err
	}
	return posShiftTotalsTx(ctx, s.db, sh.ID, sh.OpeningFloat)
}

// ClosePOSShift closes an open shift with the counted actuals per
// kind, storing the expected snapshot computed in the same
// transaction. A cart with lines blocks the close (sell it or clear
// it first); closing twice is refused by the guarded update.
func (s *Store) ClosePOSShift(ctx context.Context, shiftPublicID string, sc BranchScope, actualCash, actualCard, actualTransfer money.Piaster, actorID int64) (POSShift, error) {
	sh, err := s.posOpenShift(ctx, shiftPublicID, sc)
	if err != nil {
		return POSShift{}, err
	}
	if actualCash < 0 || actualCard < 0 || actualTransfer < 0 {
		return POSShift{}, validationErrorf("المبالغ المعدودة ما ينفعش تكون بالسالب")
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return POSShift{}, fmt.Errorf("begin close pos shift: %w", err)
	}
	defer tx.Rollback()
	status, draftID, invoiceStatus, err := posShiftCartTx(ctx, tx, sh.ID)
	if err != nil {
		return POSShift{}, err
	}
	if status != POSShiftOpen {
		return POSShift{}, validationErrorf("الوردية دي مقفولة أصلًا")
	}
	if draftID != 0 && invoiceStatus != InvoiceStatusDraft {
		// Finalised outside POS: unlink it (lines intact) and stop;
		// the next close attempt proceeds on a clean shift.
		if err := posUnlinkCartTx(ctx, tx, sh.ID, draftID); err != nil {
			return POSShift{}, err
		}
		if err := tx.Commit(); err != nil {
			return POSShift{}, fmt.Errorf("commit pos cart unlink: %w", err)
		}
		return POSShift{}, posCartFinalisedError()
	}
	if draftID != 0 {
		var lines int
		if err := tx.QueryRowContext(ctx,
			`SELECT COUNT(*) FROM invoice_lines WHERE invoice_id = ?`, draftID).Scan(&lines); err != nil {
			return POSShift{}, fmt.Errorf("count pos cart lines: %w", err)
		}
		if lines > 0 {
			return POSShift{}, validationErrorf("السلة فيها بنود لسه — كمّل البيع أو امسح السلة قبل ما تقفل الوردية")
		}
		// An empty linked draft is discarded with the close.
		if _, err := tx.ExecContext(ctx,
			`UPDATE pos_shifts SET draft_invoice_id = NULL WHERE id = ?`, sh.ID); err != nil {
			return POSShift{}, fmt.Errorf("unlink empty pos cart: %w", err)
		}
		if _, err := tx.ExecContext(ctx,
			`DELETE FROM invoices WHERE id = ? AND status = 'draft'`, draftID); err != nil {
			return POSShift{}, fmt.Errorf("delete empty pos cart: %w", err)
		}
	}
	totals, err := posShiftTotalsTx(ctx, tx, sh.ID, sh.OpeningFloat)
	if err != nil {
		return POSShift{}, err
	}
	res, err := tx.ExecContext(ctx,
		`UPDATE pos_shifts
		    SET status = 'closed', expected_cash = ?, expected_card = ?, expected_transfer = ?,
		        actual_cash = ?, actual_card = ?, actual_transfer = ?,
		        closed_by = ?, closed_at = strftime('%Y-%m-%dT%H:%M:%fZ', 'now')
		  WHERE id = ? AND status = 'open'`,
		int64(totals.ExpectedCash), int64(totals.ExpectedCard), int64(totals.ExpectedTransfer),
		int64(actualCash), int64(actualCard), int64(actualTransfer), actorID, sh.ID)
	if err != nil {
		return POSShift{}, fmt.Errorf("close pos shift: %w", err)
	}
	if affected, _ := res.RowsAffected(); affected == 0 {
		return POSShift{}, validationErrorf("الوردية دي مقفولة أصلًا")
	}
	if err := s.logCreateTx(ctx, tx, actorID, "pos.shift.close", "pos_shift", sh.PublicID, sh.BranchID); err != nil {
		return POSShift{}, err
	}
	if err := tx.Commit(); err != nil {
		return POSShift{}, fmt.Errorf("commit close pos shift: %w", err)
	}
	return s.POSShiftByPublicID(ctx, shiftPublicID, sc)
}
