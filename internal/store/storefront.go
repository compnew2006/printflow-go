package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"time"
	"unicode/utf8"

	"printflow-go/internal/limits"
	"printflow-go/internal/money"
)

// Storefront custom requests (EgyPrint item 2; migration 041).
//
// This is deliberately NOT a second quoting/invoicing/proof system.
// A public request is only an inbox row linked to the existing
// machinery:
//   - the submitter becomes (or already is) a normal tenant
//     customer, found by normalised WhatsApp mobile, so the F1
//     portal token, quotations, invoices and F2 proofs all work
//     unchanged;
//   - staff pricing creates, in ONE transaction, a quotation
//     (total = the VAT-inclusive grand, TotalsFor), a draft invoice
//     with one server-priced line (qty 1 × the net total staff
//     entered — the requested quantity rides in the label, so no
//     per-unit division can drift piasters) and its work order in
//     stage تصميم (ensureOrderForInvoiceTx, then stage/due set), so
//     the customer can approve price AND proof in the portal before
//     anything is finalised;
//   - conversion reuses finaliseTx (number, work-order limit,
//     activity log) and flips the quotation to converted, in the
//     same transaction as the request status.
// The draft invoice's created_by is 0, never the pricing user: the
// work-order page reuses a user's latest draft as their cart
// (currentDraft), and a storefront draft must never hijack it.
//
// No online payment: after conversion the portal shows a
// pay-at-shop / bank-transfer note and staff record the payment on
// the invoice with the existing payments flow (Task F4).

const (
	StorefrontStatusNew       = "new"
	StorefrontStatusPriced    = "priced"
	StorefrontStatusConverted = "converted"
	StorefrontStatusRejected  = "rejected"
)

// StorefrontWorkTypes is the public form's work-type allowlist. The
// store refuses anything else, so a forged form cannot invent types
// the inbox does not understand.
var StorefrontWorkTypes = []string{
	"فلاير / بروشور", "كروت شخصية", "بانر / أوت دور", "استيكر / ملصقات",
	"كتاب / مجلة", "تغليف / كرتون", "مطبوعات ورقية", "شغل تاني",
}

// ErrStorefrontNotFound covers unknown, foreign-customer and
// out-of-branch requests identically.
var ErrStorefrontNotFound = errors.New("طلب المتجر غير موجود")

// ErrStorefrontState refuses a lifecycle move the request's current
// status (or its approvals) does not allow.
var ErrStorefrontState = errors.New("طلب المتجر مش في حالة تسمح بالخطوة دي")

// StorefrontRequest is one storefront_requests row plus the joined
// display fields the inbox and portal render. FileStoredName is the
// random on-disk name — never rendered in a page or URL.
type StorefrontRequest struct {
	ID                  int64
	PublicID            string
	CustomerID          int64
	CustomerName        string
	CustomerPhone       string
	BranchID            int64
	BranchName          string
	WorkType            string
	Description         string
	Dimensions          string
	Qty                 int
	Material            string
	Finish              string
	NeededBy            string
	FileStoredName      string
	FileOriginalName    string
	FileExt             string
	FileSizeBytes       int64
	Status              string
	QuotationID         int64
	QuotationNumber     string
	QuotationTotal      money.Piaster // VAT-inclusive grand the customer approves
	QuotationValidUntil string
	InvoiceID           int64
	InvoiceNumber       string
	InvoiceStatus       string
	OrderID             int64
	OrderPublicID       string
	LatestProofStatus   string
	PriceApprovedAt     string
	CreatedAt           string
}

// StorefrontInput is one public submission. The file fields are
// filled by the handler's upload pipeline (receivedFile) when the
// customer attached a file; empty means no file.
type StorefrontInput struct {
	Name        string
	Phone       string
	BranchID    int64
	WorkType    string
	Description string
	Dimensions  string
	Qty         int
	Material    string
	Finish      string
	NeededBy    string

	FileStoredName   string
	FileOriginalName string
	FileExt          string
	FileSizeBytes    int64
}

// NormalizeEgyptianMobile normalises a WhatsApp mobile to the local
// 01xxxxxxxxx form (+20 / 0020 / spaces / dashes accepted) and
// reports whether it is a plausible Egyptian mobile
// (010/011/012/015 + 8 digits). Anything else is refused — the
// number is the customer's identity for reuse and follow-up, so a
// junk number would orphan the request.
func NormalizeEgyptianMobile(raw string) (string, bool) {
	var digits strings.Builder
	for _, c := range strings.TrimSpace(raw) {
		switch {
		case c >= '0' && c <= '9':
			digits.WriteRune(c)
		case c == '+' && digits.Len() == 0:
		case c == ' ' || c == '-' || c == '(' || c == ')':
		default:
			return "", false
		}
	}
	d := digits.String()
	switch {
	case strings.HasPrefix(d, "0020"):
		d = "0" + d[4:]
	case strings.HasPrefix(d, "20") && len(d) == 12:
		d = "0" + d[2:]
	}
	if len(d) != 11 || d[0] != '0' || d[1] != '1' {
		return "", false
	}
	switch d[2] {
	case '0', '1', '2', '5':
		return d, true
	}
	return "", false
}

func cappedField(name, value string, max int) (string, error) {
	value = strings.TrimSpace(value)
	if utf8.RuneCountInString(value) > max {
		return "", validationErrorf("%s طويل قوي — اختصره في %d حرف", name, max)
	}
	return value, nil
}

// ValidateStorefrontInput validates and normalises one submission
// without touching the database (branch existence is checked at
// create). The handler runs it BEFORE the upload pipeline, so an
// invalid form never stores a file; CreateStorefrontRequest runs it
// again, so the store never trusts the handler.
func ValidateStorefrontInput(in StorefrontInput) (StorefrontInput, error) {
	var err error
	if in.Name, err = cappedField("الاسم", in.Name, 100); err != nil {
		return StorefrontInput{}, err
	}
	if in.Name == "" {
		return StorefrontInput{}, validationErrorf("اكتب اسمك عشان نعرف نتواصل معاك")
	}
	phone, ok := NormalizeEgyptianMobile(in.Phone)
	if !ok {
		return StorefrontInput{}, validationErrorf("رقم الواتساب لازم يكون رقم موبايل مصري صحيح (زي 01012345678)")
	}
	in.Phone = phone
	known := false
	for _, wt := range StorefrontWorkTypes {
		if in.WorkType == wt {
			known = true
			break
		}
	}
	if !known {
		return StorefrontInput{}, validationErrorf("اختار نوع الشغل من القايمة")
	}
	if in.Description, err = cappedField("وصف الشغل", in.Description, 2000); err != nil {
		return StorefrontInput{}, err
	}
	if in.Description == "" {
		return StorefrontInput{}, validationErrorf("اكتب وصف الشغل اللي محتاجه")
	}
	if in.Dimensions, err = cappedField("المقاسات", in.Dimensions, 100); err != nil {
		return StorefrontInput{}, err
	}
	if in.Material, err = cappedField("الخامة", in.Material, 100); err != nil {
		return StorefrontInput{}, err
	}
	if in.Finish, err = cappedField("التشطيب", in.Finish, 100); err != nil {
		return StorefrontInput{}, err
	}
	if in.Qty < 1 || in.Qty > 1000000 {
		return StorefrontInput{}, validationErrorf("الكمية لازم تكون رقم من 1 لـ 1000000")
	}
	in.NeededBy = strings.TrimSpace(in.NeededBy)
	if _, err := time.Parse("2006-01-02", in.NeededBy); err != nil {
		return StorefrontInput{}, validationErrorf("اختار التاريخ اللي محتاج الشغل فيه")
	}
	if in.NeededBy < time.Now().Format("2006-01-02") {
		return StorefrontInput{}, validationErrorf("تاريخ الاستلام ما ينفعش يكون في الماضي")
	}
	if in.BranchID <= 0 {
		in.BranchID = 1
	}
	return in, nil
}

// CreateStorefrontRequest stores one public request: the customer is
// found by normalised phone (existing customers keep their record
// and name) or created through AddCustomer (customers limit
// enforced), then the inbox row + its activity entry (user 0 — the
// public submitter) commit together. Validation runs first, so a
// refused submission creates neither customer nor request.
func (s *Store) CreateStorefrontRequest(ctx context.Context, in StorefrontInput) (StorefrontRequest, Customer, error) {
	in, err := ValidateStorefrontInput(in)
	if err != nil {
		return StorefrontRequest{}, Customer{}, err
	}
	var branchName string
	err = s.db.QueryRowContext(ctx,
		"SELECT name FROM branches WHERE id = ?", in.BranchID).Scan(&branchName)
	if errors.Is(err, sql.ErrNoRows) {
		return StorefrontRequest{}, Customer{}, validationErrorf("اختار فرع الاستلام من القايمة")
	}
	if err != nil {
		return StorefrontRequest{}, Customer{}, fmt.Errorf("look up storefront branch: %w", err)
	}

	cust, found, err := s.customerByPhone(ctx, in.Phone)
	if err != nil {
		return StorefrontRequest{}, Customer{}, err
	}
	if !found {
		cust, err = s.AddCustomer(ctx, Customer{Name: in.Name, Phone: in.Phone})
		if err != nil {
			return StorefrontRequest{}, Customer{}, err
		}
	}

	publicID, err := newPublicID()
	if err != nil {
		return StorefrontRequest{}, Customer{}, fmt.Errorf("generate storefront public id: %w", err)
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return StorefrontRequest{}, Customer{}, fmt.Errorf("begin create storefront request: %w", err)
	}
	defer tx.Rollback()
	res, err := tx.ExecContext(ctx,
		`INSERT INTO storefront_requests
		   (public_id, customer_id, branch_id, work_type, description, dimensions,
		    qty, material, finish, needed_by, file_stored_name, file_original_name,
		    file_ext, file_size_bytes, status)
		 VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		publicID, cust.ID, in.BranchID, in.WorkType, in.Description, in.Dimensions,
		in.Qty, in.Material, in.Finish, in.NeededBy, in.FileStoredName,
		in.FileOriginalName, in.FileExt, in.FileSizeBytes, StorefrontStatusNew,
	)
	if err != nil {
		return StorefrontRequest{}, Customer{}, fmt.Errorf("insert storefront request: %w", err)
	}
	id, err := res.LastInsertId()
	if err != nil {
		return StorefrontRequest{}, Customer{}, fmt.Errorf("storefront request row id: %w", err)
	}
	if err := s.LogTx(ctx, tx, 0, "storefront.create", "storefront_request", publicID, in.BranchID); err != nil {
		return StorefrontRequest{}, Customer{}, err
	}
	if err := tx.Commit(); err != nil {
		return StorefrontRequest{}, Customer{}, fmt.Errorf("commit create storefront request: %w", err)
	}
	return StorefrontRequest{
		ID: id, PublicID: publicID, CustomerID: cust.ID,
		CustomerName: cust.Name, CustomerPhone: cust.Phone,
		BranchID: in.BranchID, BranchName: branchName, WorkType: in.WorkType,
		Description: in.Description, Dimensions: in.Dimensions, Qty: in.Qty,
		Material: in.Material, Finish: in.Finish, NeededBy: in.NeededBy,
		FileStoredName: in.FileStoredName, FileOriginalName: in.FileOriginalName,
		FileExt: in.FileExt, FileSizeBytes: in.FileSizeBytes,
		Status: StorefrontStatusNew,
	}, cust, nil
}

// customerByPhone finds the earliest customer whose stored phone
// normalises to phone. Stored phones are free-form (staff may have
// typed +20…), so candidates are narrowed by the last 9 digits and
// compared normalised in Go — never a substring identity match.
func (s *Store) customerByPhone(ctx context.Context, phone string) (Customer, bool, error) {
	rows, err := s.db.QueryContext(ctx,
		`SELECT id, public_id, name, phone, balance, created_at FROM customers
		  WHERE phone LIKE ? ORDER BY id LIMIT 50`, "%"+phone[2:])
	if err != nil {
		return Customer{}, false, fmt.Errorf("find customer by phone: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		var cust Customer
		var balance int64
		if err := rows.Scan(&cust.ID, &cust.PublicID, &cust.Name, &cust.Phone,
			&balance, &cust.CreatedAt); err != nil {
			return Customer{}, false, fmt.Errorf("scan customer by phone: %w", err)
		}
		if normalised, ok := NormalizeEgyptianMobile(cust.Phone); ok && normalised == phone {
			cust.Balance = money.Piaster(balance)
			return cust, true, nil
		}
	}
	if err := rows.Err(); err != nil {
		return Customer{}, false, fmt.Errorf("find customer by phone: %w", err)
	}
	return Customer{}, false, nil
}

const storefrontSelect = `SELECT r.id, r.public_id, r.customer_id, c.name, c.phone,
	r.branch_id, b.name, r.work_type, r.description, r.dimensions, r.qty,
	r.material, r.finish, r.needed_by, r.file_stored_name, r.file_original_name,
	r.file_ext, r.file_size_bytes, r.status,
	COALESCE(r.quotation_id, 0), COALESCE(q.number, ''), COALESCE(q.total, 0),
	COALESCE(q.valid_until, ''), COALESCE(r.invoice_id, 0),
	COALESCE(i.number, ''), COALESCE(i.status, ''),
	COALESCE(r.order_id, 0), COALESCE(o.public_id, ''),
	COALESCE((SELECT p.status FROM proofs p WHERE p.order_id = r.order_id
	           ORDER BY p.version DESC LIMIT 1), ''),
	COALESCE(r.price_approved_at, ''), r.created_at
	FROM storefront_requests r
	JOIN customers c ON c.id = r.customer_id
	JOIN branches b ON b.id = r.branch_id
	LEFT JOIN quotations q ON q.id = r.quotation_id
	LEFT JOIN invoices i ON i.id = r.invoice_id
	LEFT JOIN orders o ON o.id = r.order_id`

func scanStorefrontRequest(sc uploadScanner) (StorefrontRequest, error) {
	var r StorefrontRequest
	var quoteTotal int64
	err := sc.Scan(&r.ID, &r.PublicID, &r.CustomerID, &r.CustomerName, &r.CustomerPhone,
		&r.BranchID, &r.BranchName, &r.WorkType, &r.Description, &r.Dimensions, &r.Qty,
		&r.Material, &r.Finish, &r.NeededBy, &r.FileStoredName, &r.FileOriginalName,
		&r.FileExt, &r.FileSizeBytes, &r.Status, &r.QuotationID, &r.QuotationNumber,
		&quoteTotal, &r.QuotationValidUntil, &r.InvoiceID, &r.InvoiceNumber,
		&r.InvoiceStatus, &r.OrderID, &r.OrderPublicID, &r.LatestProofStatus,
		&r.PriceApprovedAt, &r.CreatedAt)
	r.QuotationTotal = money.Piaster(quoteTotal)
	return r, err
}

func (s *Store) listStorefrontRequests(ctx context.Context, where string, args ...any) ([]StorefrontRequest, error) {
	rows, err := s.db.QueryContext(ctx,
		storefrontSelect+" WHERE "+where+" ORDER BY r.id DESC", args...)
	if err != nil {
		return nil, fmt.Errorf("list storefront requests: %w", err)
	}
	defer rows.Close()
	var requests []StorefrontRequest
	for rows.Next() {
		r, err := scanStorefrontRequest(rows)
		if err != nil {
			return nil, fmt.Errorf("scan storefront request: %w", err)
		}
		requests = append(requests, r)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("list storefront requests: %w", err)
	}
	return requests, nil
}

// ListStorefrontRequests is the staff inbox under sc, newest first.
func (s *Store) ListStorefrontRequests(ctx context.Context, sc BranchScope) ([]StorefrontRequest, error) {
	where := "1 = 1"
	var args []any
	if clause, cargs := BranchScopeClause(sc); clause != "" {
		where = "r." + clause
		args = cargs
	}
	return s.listStorefrontRequests(ctx, where, args...)
}

// PortalStorefrontRequests lists the portal customer's own requests
// under the token's branch scope (branchID 0 = every branch — the
// scope storefront-issued tokens carry).
func (s *Store) PortalStorefrontRequests(ctx context.Context, customerID, branchID int64) ([]StorefrontRequest, error) {
	clause, args := portalBranchClause("r", branchID)
	return s.listStorefrontRequests(ctx, "r.customer_id = ?"+clause,
		append([]any{customerID}, args...)...)
}

// StorefrontRequestByPublicID resolves one request inside sc (staff
// file download); outside sc is ErrStorefrontNotFound.
func (s *Store) StorefrontRequestByPublicID(ctx context.Context, publicID string, sc BranchScope) (StorefrontRequest, error) {
	where := "r.public_id = ?"
	args := []any{publicID}
	if clause, cargs := BranchScopeClause(sc); clause != "" {
		where += " AND r." + clause
		args = append(args, cargs...)
	}
	r, err := scanStorefrontRequest(s.db.QueryRowContext(ctx, storefrontSelect+" WHERE "+where, args...))
	if errors.Is(err, sql.ErrNoRows) {
		return StorefrontRequest{}, ErrStorefrontNotFound
	}
	if err != nil {
		return StorefrontRequest{}, fmt.Errorf("storefront request by public id: %w", err)
	}
	return r, nil
}

// storefrontForUpdate reads one request inside tx under sc.
func storefrontForUpdate(ctx context.Context, tx *sql.Tx, publicID string, sc BranchScope) (StorefrontRequest, error) {
	where := "r.public_id = ?"
	args := []any{publicID}
	if clause, cargs := BranchScopeClause(sc); clause != "" {
		where += " AND r." + clause
		args = append(args, cargs...)
	}
	r, err := scanStorefrontRequest(tx.QueryRowContext(ctx, storefrontSelect+" WHERE "+where, args...))
	if errors.Is(err, sql.ErrNoRows) {
		return StorefrontRequest{}, ErrStorefrontNotFound
	}
	if err != nil {
		return StorefrontRequest{}, fmt.Errorf("read storefront request: %w", err)
	}
	return r, nil
}

// PriceStorefrontRequest prices a new request: quotation (grand,
// VAT included) + draft invoice (one line, qty 1 × netTotal) + work
// order in تصميم due on the needed-by date, linked to the request,
// status new -> priced — one transaction, so a refusal (invoices
// limit, unknown branch, wrong state) leaves the inbox row exactly
// as it was. branchID is the assigned branch (<= 0 keeps the
// requested branch); a branch-scoped caller may only keep/assign
// their own branch. netTotal is staff-entered piasters before VAT.
func (s *Store) PriceStorefrontRequest(ctx context.Context, publicID string, sc BranchScope, actorID, branchID int64, netTotal money.Piaster, validUntil string) (StorefrontRequest, error) {
	if netTotal <= 0 {
		return StorefrontRequest{}, validationErrorf("سعر الطلب لازم يكون أكبر من صفر")
	}
	validUntil = strings.TrimSpace(validUntil)
	if _, err := time.Parse("2006-01-02", validUntil); err != nil ||
		validUntil < time.Now().Format("2006-01-02") {
		return StorefrontRequest{}, validationErrorf("تاريخ صلاحية عرض السعر لازم يكون تاريخ صحيح مش في الماضي")
	}

	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return StorefrontRequest{}, fmt.Errorf("begin price storefront request: %w", err)
	}
	defer tx.Rollback()
	req, err := storefrontForUpdate(ctx, tx, publicID, sc)
	if err != nil {
		return StorefrontRequest{}, err
	}
	if req.Status != StorefrontStatusNew {
		return StorefrontRequest{}, ErrStorefrontState
	}
	if branchID <= 0 {
		branchID = req.BranchID
	}
	if !sc.CrossBranch && branchID != sc.BranchID {
		return StorefrontRequest{}, ErrStorefrontNotFound
	}
	var branchExists int
	if err := tx.QueryRowContext(ctx,
		"SELECT COUNT(*) FROM branches WHERE id = ?", branchID).Scan(&branchExists); err != nil {
		return StorefrontRequest{}, fmt.Errorf("look up assigned branch: %w", err)
	}
	if branchExists == 0 {
		return StorefrontRequest{}, validationErrorf("اختار فرع التنفيذ من القايمة")
	}
	if err := limits.CheckInvoicesMonth(tx, s.lim); err != nil {
		return StorefrontRequest{}, err
	}

	grand := TotalsFor(netTotal, 0).Grand
	quotePublicID, err := newPublicID()
	if err != nil {
		return StorefrontRequest{}, fmt.Errorf("generate quotation public id: %w", err)
	}
	res, err := tx.ExecContext(ctx,
		`INSERT INTO quotations
		   (public_id, number, customer_id, customer_name, total, valid_until, status, branch_id, created_by)
		 SELECT ?, CAST(COALESCE((SELECT MAX(CAST(number AS INTEGER)) FROM quotations), 0) + 1 AS TEXT),
		        ?, ?, ?, ?, 'saved', ?, ?`,
		quotePublicID, req.CustomerID, req.CustomerName, int64(grand), validUntil, branchID, actorID,
	)
	if err != nil {
		return StorefrontRequest{}, fmt.Errorf("insert storefront quotation: %w", err)
	}
	quotationID, err := res.LastInsertId()
	if err != nil {
		return StorefrontRequest{}, fmt.Errorf("storefront quotation row id: %w", err)
	}

	invoicePublicID, err := newPublicID()
	if err != nil {
		return StorefrontRequest{}, fmt.Errorf("generate invoice public id: %w", err)
	}
	// Guarded insert mirrors CreateDraft's invoices/month race guard;
	// created_by 0 so the draft never becomes a staff cart.
	res, err = tx.ExecContext(ctx,
		`INSERT INTO invoices (public_id, customer_id, status, created_by, branch_id)
		 SELECT ?, ?, ?, 0, ?
		 WHERE (SELECT COUNT(*) FROM invoices
		        WHERE strftime('%Y-%m', created_at, 'localtime') = strftime('%Y-%m', 'now', 'localtime')) < ?`,
		invoicePublicID, req.CustomerID, InvoiceStatusDraft, branchID, s.lim.MaxInvoicesMonth,
	)
	if err != nil {
		return StorefrontRequest{}, fmt.Errorf("insert storefront invoice: %w", err)
	}
	if affected, err := res.RowsAffected(); err != nil || affected == 0 {
		if err != nil {
			return StorefrontRequest{}, fmt.Errorf("storefront invoice insert rows: %w", err)
		}
		if err := limits.CheckInvoicesMonth(tx, s.lim); err != nil {
			return StorefrontRequest{}, err
		}
		return StorefrontRequest{}, limits.NewLimitError(
			"وصلت للحد الأقصى لعدد الفواتير في الشهر (%d) — تواصل مع الإدارة لزيادة الحد", s.lim.MaxInvoicesMonth)
	}
	invoiceID, err := res.LastInsertId()
	if err != nil {
		return StorefrontRequest{}, fmt.Errorf("storefront invoice row id: %w", err)
	}
	label := fmt.Sprintf("طلب متجر: %s × %d", req.WorkType, req.Qty)
	if _, err := tx.ExecContext(ctx,
		`INSERT INTO invoice_lines (invoice_id, label, qty, unit_price, line_total, pricing_json, branch_id)
		 VALUES (?, ?, 1, ?, ?, '{}', ?)`,
		invoiceID, label, int64(netTotal), int64(netTotal), branchID,
	); err != nil {
		return StorefrontRequest{}, fmt.Errorf("insert storefront invoice line: %w", err)
	}
	if err := ensureOrderForInvoiceTx(ctx, tx, invoiceID); err != nil {
		return StorefrontRequest{}, err
	}
	designStageID, _ := canonicalStageID("تصميم")
	if _, err := tx.ExecContext(ctx,
		"UPDATE orders SET stage_id = ?, due_date = ? WHERE invoice_id = ?",
		designStageID, req.NeededBy, invoiceID,
	); err != nil {
		return StorefrontRequest{}, fmt.Errorf("place storefront order in design: %w", err)
	}
	var orderID int64
	var orderPublicID string
	if err := tx.QueryRowContext(ctx,
		"SELECT id, public_id FROM orders WHERE invoice_id = ?", invoiceID,
	).Scan(&orderID, &orderPublicID); err != nil {
		return StorefrontRequest{}, fmt.Errorf("read storefront order: %w", err)
	}

	res, err = tx.ExecContext(ctx,
		`UPDATE storefront_requests
		    SET status = ?, branch_id = ?, quotation_id = ?, invoice_id = ?, order_id = ?
		  WHERE id = ? AND status = ?`,
		StorefrontStatusPriced, branchID, quotationID, invoiceID, orderID,
		req.ID, StorefrontStatusNew,
	)
	if err != nil {
		return StorefrontRequest{}, fmt.Errorf("link priced storefront request: %w", err)
	}
	if affected, err := res.RowsAffected(); err != nil || affected == 0 {
		if err != nil {
			return StorefrontRequest{}, fmt.Errorf("link priced storefront rows: %w", err)
		}
		return StorefrontRequest{}, ErrStorefrontState
	}
	if err := s.logCreateTx(ctx, tx, actorID, "storefront.price", "storefront_request", publicID, branchID); err != nil {
		return StorefrontRequest{}, err
	}
	if err := tx.Commit(); err != nil {
		return StorefrontRequest{}, fmt.Errorf("commit price storefront request: %w", err)
	}
	req.Status = StorefrontStatusPriced
	req.BranchID = branchID
	req.QuotationID = quotationID
	req.QuotationTotal = grand
	req.QuotationValidUntil = validUntil
	req.InvoiceID = invoiceID
	req.InvoiceStatus = InvoiceStatusDraft
	req.OrderID = orderID
	req.OrderPublicID = orderPublicID
	return req, nil
}

// RejectStorefrontRequest refuses a still-new request (staff inbox
// decision before pricing; a priced request is settled with the
// customer, not silently rejected under their portal approvals).
func (s *Store) RejectStorefrontRequest(ctx context.Context, publicID string, sc BranchScope, actorID int64) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("begin reject storefront request: %w", err)
	}
	defer tx.Rollback()
	req, err := storefrontForUpdate(ctx, tx, publicID, sc)
	if err != nil {
		return err
	}
	if req.Status != StorefrontStatusNew {
		return ErrStorefrontState
	}
	if _, err := tx.ExecContext(ctx,
		"UPDATE storefront_requests SET status = ? WHERE id = ? AND status = ?",
		StorefrontStatusRejected, req.ID, StorefrontStatusNew,
	); err != nil {
		return fmt.Errorf("reject storefront request: %w", err)
	}
	if err := s.logCreateTx(ctx, tx, actorID, "storefront.reject", "storefront_request", publicID, req.BranchID); err != nil {
		return err
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("commit reject storefront request: %w", err)
	}
	return nil
}

// ApproveStorefrontPrice records the portal customer's approval of
// the quotation total. Scope is the token's customer + branch
// (branchID 0 = every branch); foreign/out-of-branch/unknown is
// ErrStorefrontNotFound, an unpriced or already-approved request is
// ErrStorefrontState, and an expired quotation cannot be approved
// (staff re-price is a new request — the price the customer saw is
// never silently extended).
func (s *Store) ApproveStorefrontPrice(ctx context.Context, customerID, branchID int64, publicID string, now time.Time) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("begin approve storefront price: %w", err)
	}
	defer tx.Rollback()
	clause, args := portalBranchClause("r", branchID)
	var id int64
	var status, approvedAt, validUntil string
	var reqBranch int64
	err = tx.QueryRowContext(ctx,
		`SELECT r.id, r.status, COALESCE(r.price_approved_at, ''),
		        COALESCE(q.valid_until, ''), r.branch_id
		   FROM storefront_requests r
		   LEFT JOIN quotations q ON q.id = r.quotation_id
		  WHERE r.public_id = ? AND r.customer_id = ?`+clause,
		append([]any{publicID, customerID}, args...)...,
	).Scan(&id, &status, &approvedAt, &validUntil, &reqBranch)
	if errors.Is(err, sql.ErrNoRows) {
		return ErrStorefrontNotFound
	}
	if err != nil {
		return fmt.Errorf("look up storefront price approval: %w", err)
	}
	if status != StorefrontStatusPriced || approvedAt != "" {
		return ErrStorefrontState
	}
	if validUntil < now.Format("2006-01-02") {
		return validationErrorf("عرض السعر ده انتهت صلاحيته — تواصل مع المطبعة عشان سعر جديد")
	}
	res, err := tx.ExecContext(ctx,
		`UPDATE storefront_requests SET price_approved_at = ?
		  WHERE id = ? AND status = ? AND price_approved_at IS NULL`,
		now.UTC().Format(time.RFC3339Nano), id, StorefrontStatusPriced,
	)
	if err != nil {
		return fmt.Errorf("approve storefront price: %w", err)
	}
	if affected, err := res.RowsAffected(); err != nil || affected == 0 {
		if err != nil {
			return fmt.Errorf("approve storefront price rows: %w", err)
		}
		return ErrStorefrontState
	}
	if err := s.LogTx(ctx, tx, 0, "storefront.price_approve", "storefront_request", publicID, reqBranch); err != nil {
		return err
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("commit approve storefront price: %w", err)
	}
	return nil
}

// ConvertStorefrontRequest turns an approved request into the real
// work order/invoice: the customer must have approved the price
// (price_approved_at) AND the latest proof version (the F2 rule —
// a newer pending version after an approval blocks, exactly like
// the work ticket). Conversion finalises the draft invoice via
// finaliseTx (number, work-order limit, activity log; the order
// already exists and keeps its stage), flips the quotation to
// converted and the request to converted — one transaction.
func (s *Store) ConvertStorefrontRequest(ctx context.Context, publicID string, sc BranchScope, actorID int64) (StorefrontRequest, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return StorefrontRequest{}, fmt.Errorf("begin convert storefront request: %w", err)
	}
	defer tx.Rollback()
	req, err := storefrontForUpdate(ctx, tx, publicID, sc)
	if err != nil {
		return StorefrontRequest{}, err
	}
	if req.Status != StorefrontStatusPriced || req.PriceApprovedAt == "" ||
		req.LatestProofStatus != ProofStatusApproved {
		return StorefrontRequest{}, ErrStorefrontState
	}
	inv, err := s.finaliseTx(ctx, tx, req.InvoiceID, actorID)
	if err != nil {
		return StorefrontRequest{}, err
	}
	res, err := tx.ExecContext(ctx,
		"UPDATE quotations SET status = 'converted' WHERE id = ? AND status = 'saved'",
		req.QuotationID,
	)
	if err != nil {
		return StorefrontRequest{}, fmt.Errorf("convert storefront quotation: %w", err)
	}
	if affected, err := res.RowsAffected(); err != nil || affected == 0 {
		if err != nil {
			return StorefrontRequest{}, fmt.Errorf("convert storefront quotation rows: %w", err)
		}
		return StorefrontRequest{}, ErrStorefrontState
	}
	if _, err := tx.ExecContext(ctx,
		"UPDATE storefront_requests SET status = ? WHERE id = ? AND status = ?",
		StorefrontStatusConverted, req.ID, StorefrontStatusPriced,
	); err != nil {
		return StorefrontRequest{}, fmt.Errorf("convert storefront request: %w", err)
	}
	if err := s.logCreateTx(ctx, tx, actorID, "storefront.convert", "storefront_request", publicID, req.BranchID); err != nil {
		return StorefrontRequest{}, err
	}
	if err := tx.Commit(); err != nil {
		return StorefrontRequest{}, fmt.Errorf("commit convert storefront request: %w", err)
	}
	req.Status = StorefrontStatusConverted
	req.InvoiceNumber = inv.Number
	req.InvoiceStatus = inv.Status
	return req, nil
}
