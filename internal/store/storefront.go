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
	"printflow-go/internal/portal"
	"printflow-go/internal/pricing"
)

// Storefront custom requests (EgyPrint item 2; migrations 041 + 043).
//
// This is deliberately NOT a second quoting/invoicing/proof system.
// A public request is only an inbox row linked to the existing
// machinery:
//   - the submitter becomes (or already is) a normal tenant
//     customer, found by normalised WhatsApp mobile, so quotations,
//     invoices and F2 proofs all work unchanged. BUT a phone number
//     typed into a public form proves no identity: matching an
//     existing customer by phone must never yield a credential for
//     that customer. The submit therefore issues a purpose-scoped
//     token (migration 043) bound to this one request — it sees and
//     decides only this request's quote/proof, never customer
//     history, and issuing it never revokes the customer's real
//     portal link. A customer minted by the storefront is
//     quarantined (customers.storefront_pending) and capped until
//     staff price (accept) one of their requests;
//   - staff pricing creates, in ONE transaction, a quotation
//     (total = the VAT-inclusive grand, TotalsFor), a draft invoice
//     with one server-priced line (qty 1 × the net total staff
//     entered — the requested quantity rides in the label, so no
//     per-unit division can drift piasters) and its work order in
//     stage تصميم (ensureOrderForInvoiceTx, then stage/due set), so
//     the customer can approve price AND proof in the portal before
//     anything is finalised;
//   - conversion reuses finaliseTx (number, activity log) and flips
//     the quotation to converted, in the same transaction as the
//     request status, after re-verifying the linked invoice still
//     matches the approved quote (customer, no discount, grand).
//     The work-orders/month cap is checked at pricing, when the
//     order is created — conversion never double-counts it. A
//     storefront-linked invoice/quotation cannot be mutated through
//     the generic invoice/quotation paths while the request is
//     unconverted (ErrStorefrontState, see the guards in
//     invoices.go/quotations.go).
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

// StorefrontTokenPurpose is the only purpose a request-scoped token
// may carry (migration 043 CHECK). It is deliberately distinct from
// portal.Purpose: a scoped token can never verify as a portal token.
const StorefrontTokenPurpose = "storefront_request"

// Public-submit abuse caps, enforced in the create transaction so
// concurrent submits cannot race past them. The handler's rate
// limits bound speed; these bound the standing damage:
//   - pending (status 'new') requests tenant-wide — the staff inbox
//     cannot be flooded past this;
//   - pending requests per customer — one phone cannot fill it;
//   - quarantined storefront-created customers awaiting staff
//     acceptance — public spam cannot eat the tenant customer limit.
const (
	MaxStorefrontPendingRequests    = 200
	MaxStorefrontPendingPerCustomer = 10
	MaxStorefrontPendingCustomers   = 50
)

// StorefrontToken is one request-scoped link row (migration 043).
// BranchID is the request's branch, never 0. The raw token is never
// on this struct; TokenHash is populated only by
// StorefrontTokenByHash for the constant-time verify.
type StorefrontToken struct {
	ID         int64
	PublicID   string
	RequestID  int64
	TokenHash  string
	Purpose    string
	BranchID   int64
	ExpiresAt  string
	RevokedAt  string
	LastUsedAt string
	CreatedAt  string
}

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
	// Cart/coupon/delivery snapshot (migration 074), computed
	// server-side at submit; zero/empty for a plain custom request.
	CartItems        []CartLine
	CartSubtotal     money.Piaster
	CouponCode       string
	CouponDiscount   money.Piaster
	DeliveryZoneName string
	DeliveryFee      money.Piaster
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

	// Optional cart (pos_products claims — priced server-side),
	// coupon code and delivery zone (migration 074). Empty = the
	// plain custom request, unchanged.
	CartItems            []CartItemInput
	CouponCode           string
	DeliveryZonePublicID string
}

// NormalizeEgyptianMobile normalises a WhatsApp mobile to the local
// 01xxxxxxxxx form (+20 / 0020 / spaces / dashes / Arabic-Indic
// digits accepted) and reports whether it is a plausible Egyptian
// mobile (010/011/012/015 + 8 digits). Anything else is refused —
// the number is the customer's identity for reuse and follow-up, so
// a junk number would orphan the request.
func NormalizeEgyptianMobile(raw string) (string, bool) {
	var digits strings.Builder
	for _, c := range strings.TrimSpace(raw) {
		switch {
		case c >= '0' && c <= '9':
			digits.WriteRune(c)
		case c >= '٠' && c <= '٩': // Arabic-Indic digits
			digits.WriteRune('0' + (c - '٠'))
		case c >= '۰' && c <= '۹': // Eastern Arabic digits
			digits.WriteRune('0' + (c - '۰'))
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

// phoneNormValue is the searchable normalised form stored in
// customers.phone_norm/whatsapp_norm (migrations 079/080): the
// normalised Egyptian mobile, or "" when raw is not one. Dedupe
// matches on this column, so separators and mixed Arabic/Latin
// digits in the stored number cannot hide an existing customer.
func phoneNormValue(raw string) string {
	if n, ok := NormalizeEgyptianMobile(raw); ok {
		return n
	}
	return ""
}

func cappedField(name, value string, max int) (string, error) {
	value = strings.TrimSpace(value)
	if utf8.RuneCountInString(value) > max {
		return "", validationErrorf("%s طويل قوي — اختصره في %s", name, pricing.ArabicCountLabel(max, "حرف", "حرفان", "أحرف"))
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
	in.CouponCode = NormalizeCouponCode(in.CouponCode)
	in.DeliveryZonePublicID = strings.TrimSpace(in.DeliveryZonePublicID)
	if len(in.CartItems) > MaxCartLines {
		return StorefrontInput{}, validationErrorf("السلة فيها منتجات كتير — اختصرها شوية")
	}
	return in, nil
}

// CreateStorefrontRequest stores one public request and issues its
// request-scoped token, all in ONE transaction (BEGIN IMMEDIATE, so
// concurrent submits serialise): branch check, abuse caps, customer
// dedupe by normalised phone (an existing customer keeps their
// record and name; a new one is created quarantined —
// storefront_pending — under the customers limit), the inbox row,
// the scoped token (hash only, branch = request branch, 30-day TTL)
// and both audit entries (storefront.create + storefront.token_issue,
// user 0 — the public submitter; never the token or its hash) commit
// or roll back together. Serialising dedupe inside the transaction
// is what makes same-phone races create exactly one customer.
//
// The returned raw token is the ONLY credential a public submit ever
// yields: scoped to this request, it cannot open the portal, see
// customer history, or revoke the customer's real portal link.
func (s *Store) CreateStorefrontRequest(ctx context.Context, in StorefrontInput) (StorefrontRequest, Customer, string, error) {
	in, err := ValidateStorefrontInput(in)
	if err != nil {
		return StorefrontRequest{}, Customer{}, "", err
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return StorefrontRequest{}, Customer{}, "", fmt.Errorf("begin create storefront request: %w", err)
	}
	defer tx.Rollback()

	var branchName string
	err = tx.QueryRowContext(ctx,
		"SELECT name FROM branches WHERE id = ?", in.BranchID).Scan(&branchName)
	if errors.Is(err, sql.ErrNoRows) {
		return StorefrontRequest{}, Customer{}, "", validationErrorf("اختار فرع الاستلام من القايمة")
	}
	if err != nil {
		return StorefrontRequest{}, Customer{}, "", fmt.Errorf("look up storefront branch: %w", err)
	}

	// Store settings + cart/coupon/delivery snapshot (migration
	// 074), resolved inside the transaction from pos_products, the
	// coupon row and the zone row — client claims carry only ids,
	// quantities and the code; every amount is server-computed.
	settings, err := s.StoreSettings(ctx)
	if err != nil {
		return StorefrontRequest{}, Customer{}, "", err
	}
	if !settings.Open {
		return StorefrontRequest{}, Customer{}, "", validationErrorf(
			"المتجر مقفول مؤقتًا — كلمنا واتساب وهنساعدك")
	}
	cartLines, cartSubtotal, err := resolveCartLines(ctx, tx, in.CartItems)
	if err != nil {
		return StorefrontRequest{}, Customer{}, "", err
	}
	if cartSubtotal > 0 && cartSubtotal < settings.MinOrder {
		return StorefrontRequest{}, Customer{}, "", validationErrorf(
			"الحد الأدنى للطلب %s جنيه", settings.MinOrder.String())
	}
	var couponDiscount money.Piaster
	var couponID int64
	if in.CouponCode != "" {
		coupon, err := couponByCodeTx(ctx, tx, in.CouponCode)
		if errors.Is(err, ErrStoreAdminNotFound) {
			return StorefrontRequest{}, Customer{}, "", validationErrorf("كود الخصم ده مش صحيح")
		}
		if err != nil {
			return StorefrontRequest{}, Customer{}, "", err
		}
		couponID = coupon.ID
		couponDiscount, err = CouponDiscount(coupon, cartSubtotal, time.Now())
		if err != nil {
			return StorefrontRequest{}, Customer{}, "", err
		}
	}
	var deliveryZoneName string
	var deliveryFee money.Piaster
	if in.DeliveryZonePublicID != "" {
		var fee int64
		err := tx.QueryRowContext(ctx,
			`SELECT name, fee FROM store_delivery_zones
			  WHERE public_id = ? AND active = 1`, in.DeliveryZonePublicID,
		).Scan(&deliveryZoneName, &fee)
		if errors.Is(err, sql.ErrNoRows) {
			return StorefrontRequest{}, Customer{}, "", validationErrorf("اختار منطقة التوصيل من القايمة")
		}
		if err != nil {
			return StorefrontRequest{}, Customer{}, "", fmt.Errorf("look up delivery zone: %w", err)
		}
		deliveryFee = money.Piaster(fee)
	}

	// Tenant pending-request cap, before any row is created.
	var pending int
	if err := tx.QueryRowContext(ctx,
		"SELECT COUNT(*) FROM storefront_requests WHERE status = ?",
		StorefrontStatusNew).Scan(&pending); err != nil {
		return StorefrontRequest{}, Customer{}, "", fmt.Errorf("count pending storefront requests: %w", err)
	}
	if pending >= MaxStorefrontPendingRequests {
		return StorefrontRequest{}, Customer{}, "", validationErrorf(
			"المطبعة عندها طلبات كتير مستنية المراجعة دلوقتي — كلمنا واتساب وهنساعدك على طول")
	}

	cust, found, err := customerByPhoneTx(ctx, tx, in.Phone)
	if err != nil {
		return StorefrontRequest{}, Customer{}, "", err
	}
	if !found {
		// Quarantine cap: unvetted storefront-created customers.
		var pendingCustomers int
		if err := tx.QueryRowContext(ctx,
			"SELECT COUNT(*) FROM customers WHERE storefront_pending = 1").Scan(&pendingCustomers); err != nil {
			return StorefrontRequest{}, Customer{}, "", fmt.Errorf("count pending storefront customers: %w", err)
		}
		if pendingCustomers >= MaxStorefrontPendingCustomers {
			return StorefrontRequest{}, Customer{}, "", validationErrorf(
				"المطبعة عندها طلبات كتير مستنية المراجعة دلوقتي — كلمنا واتساب وهنساعدك على طول")
		}
		if err := limits.CheckCustomers(tx, s.lim); err != nil {
			return StorefrontRequest{}, Customer{}, "", err
		}
		custPublicID, err := newPublicID()
		if err != nil {
			return StorefrontRequest{}, Customer{}, "", fmt.Errorf("generate customer public id: %w", err)
		}
		// Guarded insert mirrors AddCustomer's customers-limit race
		// guard; storefront_pending marks the quarantine.
		res, err := tx.ExecContext(ctx,
			`INSERT INTO customers (public_id, name, phone, phone_norm, balance, storefront_pending)
			 SELECT ?, ?, ?, ?, 0, 1 WHERE (SELECT COUNT(*) FROM customers) < ?`,
			custPublicID, in.Name, in.Phone, phoneNormValue(in.Phone), s.lim.MaxCustomers)
		if err != nil {
			return StorefrontRequest{}, Customer{}, "", fmt.Errorf("insert storefront customer: %w", err)
		}
		if affected, err := res.RowsAffected(); err != nil || affected == 0 {
			if err != nil {
				return StorefrontRequest{}, Customer{}, "", fmt.Errorf("storefront customer insert rows: %w", err)
			}
			if err := limits.CheckCustomers(tx, s.lim); err != nil {
				return StorefrontRequest{}, Customer{}, "", err
			}
			return StorefrontRequest{}, Customer{}, "", limits.NewLimitError(
				"وصلت للحد الأقصى لعدد العملاء (%d) — تواصل مع الإدارة لزيادة الحد", s.lim.MaxCustomers)
		}
		custID, err := res.LastInsertId()
		if err != nil {
			return StorefrontRequest{}, Customer{}, "", fmt.Errorf("storefront customer row id: %w", err)
		}
		cust = Customer{ID: custID, PublicID: custPublicID, Name: in.Name, Phone: in.Phone}
	} else {
		// Per-customer pending cap (existing customer only; a new
		// customer has zero pending by construction).
		var custPending int
		if err := tx.QueryRowContext(ctx,
			"SELECT COUNT(*) FROM storefront_requests WHERE customer_id = ? AND status = ?",
			cust.ID, StorefrontStatusNew).Scan(&custPending); err != nil {
			return StorefrontRequest{}, Customer{}, "", fmt.Errorf("count customer pending requests: %w", err)
		}
		if custPending >= MaxStorefrontPendingPerCustomer {
			return StorefrontRequest{}, Customer{}, "", validationErrorf(
				"عندك طلبات كتير مستنية التسعير — استنى لما نراجعها أو كلمنا واتساب")
		}
	}

	publicID, err := newPublicID()
	if err != nil {
		return StorefrontRequest{}, Customer{}, "", fmt.Errorf("generate storefront public id: %w", err)
	}
	res, err := tx.ExecContext(ctx,
		`INSERT INTO storefront_requests
		   (public_id, customer_id, branch_id, work_type, description, dimensions,
		    qty, material, finish, needed_by, file_stored_name, file_original_name,
		    file_ext, file_size_bytes, status, cart_json, cart_subtotal, coupon_code,
		    coupon_discount, delivery_zone_name, delivery_fee)
		 VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		publicID, cust.ID, in.BranchID, in.WorkType, in.Description, in.Dimensions,
		in.Qty, in.Material, in.Finish, in.NeededBy, in.FileStoredName,
		in.FileOriginalName, in.FileExt, in.FileSizeBytes, StorefrontStatusNew,
		cartSnapshotJSON(cartLines), int64(cartSubtotal), in.CouponCode,
		int64(couponDiscount), deliveryZoneName, int64(deliveryFee),
	)
	if err != nil {
		return StorefrontRequest{}, Customer{}, "", fmt.Errorf("insert storefront request: %w", err)
	}
	id, err := res.LastInsertId()
	if err != nil {
		return StorefrontRequest{}, Customer{}, "", fmt.Errorf("storefront request row id: %w", err)
	}

	// Purpose-scoped token for THIS request only. No portal token is
	// issued, superseded or revoked here — ever.
	raw, err := portal.NewToken()
	if err != nil {
		return StorefrontRequest{}, Customer{}, "", fmt.Errorf("generate storefront token: %w", err)
	}
	tokenPublicID, err := newPublicID()
	if err != nil {
		return StorefrontRequest{}, Customer{}, "", fmt.Errorf("generate storefront token public id: %w", err)
	}
	expiresAt := time.Now().UTC().Add(portal.TTL).Format(time.RFC3339Nano)
	if _, err := tx.ExecContext(ctx,
		`INSERT INTO storefront_request_tokens
		   (public_id, request_id, token_hash, purpose, branch_id, expires_at)
		 VALUES (?, ?, ?, ?, ?, ?)`,
		tokenPublicID, id, portal.HashToken(raw), StorefrontTokenPurpose,
		in.BranchID, expiresAt,
	); err != nil {
		return StorefrontRequest{}, Customer{}, "", fmt.Errorf("insert storefront token: %w", err)
	}
	// Consume one coupon use in the same transaction (guarded, so
	// concurrent submits cannot overshoot max_uses); rejecting the
	// request releases it (RejectStorefrontRequest).
	if couponID > 0 {
		res, err := tx.ExecContext(ctx,
			`UPDATE store_coupons SET used_count = used_count + 1
			  WHERE id = ? AND (max_uses = 0 OR used_count < max_uses)`, couponID)
		if err != nil {
			return StorefrontRequest{}, Customer{}, "", fmt.Errorf("consume coupon use: %w", err)
		}
		if affected, err := res.RowsAffected(); err != nil || affected == 0 {
			if err != nil {
				return StorefrontRequest{}, Customer{}, "", fmt.Errorf("consume coupon rows: %w", err)
			}
			return StorefrontRequest{}, Customer{}, "", validationErrorf("كود الخصم ده خلصت مرات استخدامه")
		}
	}
	if err := s.LogTx(ctx, tx, 0, "storefront.create", "storefront_request", publicID, in.BranchID); err != nil {
		return StorefrontRequest{}, Customer{}, "", err
	}
	if err := s.LogTx(ctx, tx, 0, "storefront.token_issue", "storefront_request", publicID, in.BranchID); err != nil {
		return StorefrontRequest{}, Customer{}, "", err
	}
	if err := tx.Commit(); err != nil {
		return StorefrontRequest{}, Customer{}, "", fmt.Errorf("commit create storefront request: %w", err)
	}
	return StorefrontRequest{
		ID: id, PublicID: publicID, CustomerID: cust.ID,
		CustomerName: cust.Name, CustomerPhone: cust.Phone,
		BranchID: in.BranchID, BranchName: branchName, WorkType: in.WorkType,
		Description: in.Description, Dimensions: in.Dimensions, Qty: in.Qty,
		Material: in.Material, Finish: in.Finish, NeededBy: in.NeededBy,
		FileStoredName: in.FileStoredName, FileOriginalName: in.FileOriginalName,
		FileExt: in.FileExt, FileSizeBytes: in.FileSizeBytes,
		Status:           StorefrontStatusNew,
		CartItems:        cartLines,
		CartSubtotal:     cartSubtotal,
		CouponCode:       in.CouponCode,
		CouponDiscount:   couponDiscount,
		DeliveryZoneName: deliveryZoneName,
		DeliveryFee:      deliveryFee,
	}, cust, raw, nil
}

// customerByPhoneTx finds the earliest customer whose stored phone
// OR whatsapp normalises to phone, inside the caller's transaction
// (the dedupe race guard: BEGIN IMMEDIATE serialises same-phone
// submits, so the loser finds the winner's customer instead of
// minting a second). Stored numbers are free-form — staff may have
// typed +20…, spaces/dashes inside the number, Arabic-Indic
// digits, or put the mobile in the whatsapp field — so the match
// runs on the maintained phone_norm/whatsapp_norm columns
// (migrations 079/080), with a last-4 legacy scan only for rows written
// outside the maintained paths. Never a substring identity match.
func customerByPhoneTx(ctx context.Context, tx *sql.Tx, phone string) (Customer, bool, error) {
	// Fast path: exact match on the normalised columns.
	var cust Customer
	var balance int64
	err := tx.QueryRowContext(ctx,
		`SELECT id, public_id, name, phone, whatsapp, balance, created_at FROM customers
		  WHERE phone_norm = ? OR whatsapp_norm = ? ORDER BY id LIMIT 1`,
		phone, phone).Scan(&cust.ID, &cust.PublicID, &cust.Name, &cust.Phone,
		&cust.WhatsApp, &balance, &cust.CreatedAt)
	if err == nil {
		cust.Balance = money.Piaster(balance)
		return cust, true, nil
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return Customer{}, false, fmt.Errorf("find customer by phone: %w", err)
	}
	// Legacy fallback: rows written outside the maintained paths
	// (raw seed/import) have empty norm columns; narrow those by
	// last-4 in each digit script and compare normalised in Go.
	last4 := phone[len(phone)-4:]
	patterns := []string{"%" + last4 + "%"}
	for _, zero := range []rune{'٠', '۰'} {
		var b strings.Builder
		b.WriteByte('%')
		for _, d := range last4 {
			b.WriteRune(zero + (d - '0'))
		}
		b.WriteByte('%')
		patterns = append(patterns, b.String())
	}
	rows, err := tx.QueryContext(ctx,
		`SELECT id, public_id, name, phone, whatsapp, balance, created_at FROM customers
		  WHERE phone_norm = '' AND whatsapp_norm = ''
		    AND (phone LIKE ? OR phone LIKE ? OR phone LIKE ?
		     OR whatsapp LIKE ? OR whatsapp LIKE ? OR whatsapp LIKE ?)
		  ORDER BY id LIMIT 500`,
		patterns[0], patterns[1], patterns[2], patterns[0], patterns[1], patterns[2])
	if err != nil {
		return Customer{}, false, fmt.Errorf("find customer by phone: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		var cust Customer
		var balance int64
		if err := rows.Scan(&cust.ID, &cust.PublicID, &cust.Name, &cust.Phone, &cust.WhatsApp,
			&balance, &cust.CreatedAt); err != nil {
			return Customer{}, false, fmt.Errorf("scan customer by phone: %w", err)
		}
		for _, stored := range []string{cust.Phone, cust.WhatsApp} {
			if normalised, ok := NormalizeEgyptianMobile(stored); ok && normalised == phone {
				cust.Balance = money.Piaster(balance)
				return cust, true, nil
			}
		}
	}
	if err := rows.Err(); err != nil {
		return Customer{}, false, fmt.Errorf("find customer by phone: %w", err)
	}
	return Customer{}, false, nil
}

// StorefrontTokenByHash resolves a presented scoped token's hash to
// its row and its ONE request, whatever state the row is in (live,
// expired, revoked) — portal.Verify with StorefrontTokenPurpose in
// the handler decides, and every failure renders the same generic
// 404. The request is joined with its branch pinned to the token's
// branch: a token whose branch no longer matches its request (which
// pricing prevents by moving both together) resolves to nothing.
func (s *Store) StorefrontTokenByHash(ctx context.Context, tokenHash string) (StorefrontToken, StorefrontRequest, error) {
	var tok StorefrontToken
	var revokedAt, lastUsedAt sql.NullString
	err := s.db.QueryRowContext(ctx,
		`SELECT id, public_id, request_id, token_hash, purpose, branch_id,
		        expires_at, revoked_at, last_used_at, created_at
		   FROM storefront_request_tokens WHERE token_hash = ?`, tokenHash,
	).Scan(&tok.ID, &tok.PublicID, &tok.RequestID, &tok.TokenHash, &tok.Purpose,
		&tok.BranchID, &tok.ExpiresAt, &revokedAt, &lastUsedAt, &tok.CreatedAt)
	if errors.Is(err, sql.ErrNoRows) {
		return StorefrontToken{}, StorefrontRequest{}, ErrStorefrontNotFound
	}
	if err != nil {
		return StorefrontToken{}, StorefrontRequest{}, fmt.Errorf("look up storefront token: %w", err)
	}
	tok.RevokedAt = revokedAt.String
	tok.LastUsedAt = lastUsedAt.String
	req, err := scanStorefrontRequest(s.db.QueryRowContext(ctx,
		storefrontSelect+" WHERE r.id = ? AND r.branch_id = ?", tok.RequestID, tok.BranchID))
	if errors.Is(err, sql.ErrNoRows) {
		return StorefrontToken{}, StorefrontRequest{}, ErrStorefrontNotFound
	}
	if err != nil {
		return StorefrontToken{}, StorefrontRequest{}, fmt.Errorf("look up scoped storefront request: %w", err)
	}
	return tok, req, nil
}

// TouchStorefrontToken records a successful scoped-link visit, at
// most once per portalTouchThrottle — the TouchPortalToken pattern,
// same unauthenticated-write bound. Best-effort by contract.
func (s *Store) TouchStorefrontToken(ctx context.Context, tokenID int64) error {
	now := time.Now().UTC().Format(time.RFC3339Nano)
	throttle := fmt.Sprintf("-%d seconds", int64(portalTouchThrottle/time.Second))
	if _, err := s.db.ExecContext(ctx,
		`UPDATE storefront_request_tokens SET last_used_at = ?
		  WHERE id = ?
		    AND (julianday(last_used_at) IS NULL
		         OR julianday(last_used_at) <= julianday(?, ?))`,
		now, tokenID, now, throttle,
	); err != nil {
		return fmt.Errorf("touch storefront token: %w", err)
	}
	return nil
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
	COALESCE(r.price_approved_at, ''), r.created_at,
	r.cart_json, r.cart_subtotal, r.coupon_code, r.coupon_discount,
	r.delivery_zone_name, r.delivery_fee
	FROM storefront_requests r
	JOIN customers c ON c.id = r.customer_id
	JOIN branches b ON b.id = r.branch_id
	LEFT JOIN quotations q ON q.id = r.quotation_id
	LEFT JOIN invoices i ON i.id = r.invoice_id
	LEFT JOIN orders o ON o.id = r.order_id`

func scanStorefrontRequest(sc uploadScanner) (StorefrontRequest, error) {
	var r StorefrontRequest
	var quoteTotal, cartSubtotal, couponDiscount, deliveryFee int64
	var cartJSON string
	err := sc.Scan(&r.ID, &r.PublicID, &r.CustomerID, &r.CustomerName, &r.CustomerPhone,
		&r.BranchID, &r.BranchName, &r.WorkType, &r.Description, &r.Dimensions, &r.Qty,
		&r.Material, &r.Finish, &r.NeededBy, &r.FileStoredName, &r.FileOriginalName,
		&r.FileExt, &r.FileSizeBytes, &r.Status, &r.QuotationID, &r.QuotationNumber,
		&quoteTotal, &r.QuotationValidUntil, &r.InvoiceID, &r.InvoiceNumber,
		&r.InvoiceStatus, &r.OrderID, &r.OrderPublicID, &r.LatestProofStatus,
		&r.PriceApprovedAt, &r.CreatedAt,
		&cartJSON, &cartSubtotal, &r.CouponCode, &couponDiscount,
		&r.DeliveryZoneName, &deliveryFee)
	r.QuotationTotal = money.Piaster(quoteTotal)
	r.CartItems = parseCartSnapshot(cartJSON)
	r.CartSubtotal = money.Piaster(cartSubtotal)
	r.CouponDiscount = money.Piaster(couponDiscount)
	r.DeliveryFee = money.Piaster(deliveryFee)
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
func (s *Store) ListStorefrontRequests(ctx context.Context, sc BranchScope, limit, offset int) ([]StorefrontRequest, int, error) {
	where := "1 = 1"
	var args []any
	if clause, cargs := BranchScopeClause(sc); clause != "" {
		where = "r." + clause
		args = cargs
	}
	if limit <= 0 {
		limit = 50
	}
	if offset < 0 {
		offset = 0
	}
	var total int
	if err := s.db.QueryRowContext(ctx,
		"SELECT COUNT(*) FROM storefront_requests r WHERE "+where, args...).Scan(&total); err != nil {
		return nil, 0, fmt.Errorf("count storefront requests: %w", err)
	}
	rows, err := s.db.QueryContext(ctx,
		storefrontSelect+" WHERE "+where+" ORDER BY r.id DESC LIMIT ? OFFSET ?",
		append(append([]any{}, args...), limit, offset)...)
	if err != nil {
		return nil, 0, fmt.Errorf("list storefront requests: %w", err)
	}
	defer rows.Close()
	var requests []StorefrontRequest
	for rows.Next() {
		r, err := scanStorefrontRequest(rows)
		if err != nil {
			return nil, 0, fmt.Errorf("scan storefront request: %w", err)
		}
		requests = append(requests, r)
	}
	if err := rows.Err(); err != nil {
		return nil, 0, fmt.Errorf("list storefront requests: %w", err)
	}
	return requests, total, nil
}

// PortalStorefrontRequests lists the portal customer's own requests
// under the real portal token's branch scope (branchID 0 = every
// branch, the branches.cross-issued portal scope). The scoped
// storefront token never reaches this: it resolves to one request
// via StorefrontTokenByHash.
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
	// Pricing creates the work order (below), so the
	// work-orders/month cap is checked HERE — conversion reuses the
	// existing order and must not double-count it (finaliseTx skips
	// the check when the order already exists).
	if err := limits.CheckWorkOrdersMonth(tx, s.lim); err != nil {
		return StorefrontRequest{}, err
	}

	org, err := s.OrgSettings(ctx)
	if err != nil {
		return StorefrontRequest{}, err
	}
	// Coupon/delivery snapshot (migration 074) applies server-side
	// here: staff enter the gross net, the stored discount comes
	// off and the delivery fee goes on before VAT. The customer
	// approves the resulting grand, so nothing is silently repriced.
	effectiveNet := netTotal - req.CouponDiscount + req.DeliveryFee
	if effectiveNet <= 0 {
		return StorefrontRequest{}, validationErrorf(
			"السعر بعد خصم الكوبون لازم يكون أكبر من صفر — راجع السعر المدخل")
	}
	grand := TotalsForVAT(effectiveNet, 0, org.VATBps).Grand
	quotePublicID, err := newPublicID()
	if err != nil {
		return StorefrontRequest{}, fmt.Errorf("generate quotation public id: %w", err)
	}
	quoteNumber, err := claimNumberTx(ctx, tx, "quote")
	if err != nil {
		return StorefrontRequest{}, err
	}
	res, err := tx.ExecContext(ctx,
		`INSERT INTO quotations
		   (public_id, number, customer_id, customer_name, total, valid_until, status, branch_id, created_by)
		 VALUES (?, ?, ?, ?, ?, ?, 'saved', ?, ?)`,
		quotePublicID, quoteNumber, req.CustomerID, req.CustomerName, int64(grand), validUntil, branchID, actorID,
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
		`INSERT INTO invoices (public_id, customer_id, status, created_by, branch_id, vat_bps)
		 SELECT ?, ?, ?, 0, ?, COALESCE((SELECT vat_bps FROM org_settings WHERE id = 1), 1400)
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
	if req.CouponDiscount > 0 {
		label += fmt.Sprintf(" (خصم كوبون %s: -%s)", req.CouponCode, req.CouponDiscount.String())
	}
	if req.DeliveryFee > 0 {
		label += fmt.Sprintf(" (توصيل %s: +%s)", req.DeliveryZoneName, req.DeliveryFee.String())
	}
	if _, err := tx.ExecContext(ctx,
		`INSERT INTO invoice_lines (invoice_id, label, qty, unit_price, line_total, pricing_json, branch_id)
		 VALUES (?, ?, 1, ?, ?, '{}', ?)`,
		invoiceID, label, int64(effectiveNet), int64(effectiveNet), branchID,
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
	// The scoped token's branch follows the request's assigned
	// branch, keeping token.branch_id = request.branch_id; and
	// pricing is staff acceptance, so a quarantined storefront
	// customer leaves quarantine.
	if _, err := tx.ExecContext(ctx,
		"UPDATE storefront_request_tokens SET branch_id = ? WHERE request_id = ?",
		branchID, req.ID); err != nil {
		return StorefrontRequest{}, fmt.Errorf("move storefront token branch: %w", err)
	}
	if _, err := tx.ExecContext(ctx,
		"UPDATE customers SET storefront_pending = 0 WHERE id = ?",
		req.CustomerID); err != nil {
		return StorefrontRequest{}, fmt.Errorf("clear storefront customer quarantine: %w", err)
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
	// Release the coupon use consumed at submit (floor 0; the code
	// may have been deleted since — then this matches nothing).
	if req.CouponCode != "" {
		if _, err := tx.ExecContext(ctx,
			`UPDATE store_coupons SET used_count = MAX(used_count - 1, 0)
			  WHERE code = ?`, req.CouponCode); err != nil {
			return fmt.Errorf("release coupon use: %w", err)
		}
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
// the quotation total. Scope is the real portal token's customer +
// branch (branchID 0 = every branch); foreign/out-of-branch/unknown
// is ErrStorefrontNotFound, an unpriced or already-approved request
// is ErrStorefrontState, and an expired quotation cannot be approved
// (staff re-price is a new request — the price the customer saw is
// never silently extended).
func (s *Store) ApproveStorefrontPrice(ctx context.Context, customerID, branchID int64, publicID string, now time.Time) error {
	clause, args := portalBranchClause("r", branchID)
	return s.approveStorefrontPrice(ctx,
		"r.public_id = ? AND r.customer_id = ?"+clause,
		append([]any{publicID, customerID}, args...), now)
}

// ApproveStorefrontPriceScoped is ApproveStorefrontPrice for the
// request-scoped token: scope is exactly that one request in exactly
// its branch (branchID is the token's branch, never 0). There is no
// parameter that can widen it to another request or customer.
func (s *Store) ApproveStorefrontPriceScoped(ctx context.Context, requestID, branchID int64, now time.Time) error {
	return s.approveStorefrontPrice(ctx,
		"r.id = ? AND r.branch_id = ?", []any{requestID, branchID}, now)
}

func (s *Store) approveStorefrontPrice(ctx context.Context, where string, args []any, now time.Time) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("begin approve storefront price: %w", err)
	}
	defer tx.Rollback()
	var id int64
	var publicID, status, approvedAt, validUntil string
	var reqBranch int64
	err = tx.QueryRowContext(ctx,
		`SELECT r.id, r.public_id, r.status, COALESCE(r.price_approved_at, ''),
		        COALESCE(q.valid_until, ''), r.branch_id
		   FROM storefront_requests r
		   LEFT JOIN quotations q ON q.id = r.quotation_id
		  WHERE `+where, args...,
	).Scan(&id, &publicID, &status, &approvedAt, &validUntil, &reqBranch)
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
// the work ticket). Before finalising it RE-VERIFIES the linked
// rows still match what the customer approved — invoice still a
// draft for the request's customer with no discount and no POS fee
// (fee_amount, migration 042: it raises the finalised grand above
// the quotation total without touching the line sum), its recomputed
// grand still the quotation total, quotation still saved for the
// same customer — so a mutation that slipped past the generic-path
// guards (or direct DB tampering) is a clean ErrStorefrontState,
// never a silently wrong finalised invoice or a stuck 500.
// Conversion finalises via finaliseTx (number, activity log; the
// order already exists from pricing and keeps its stage), flips the
// quotation to converted and the request to converted — one
// transaction.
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
	// Re-verify the linked invoice/quotation against the approval.
	var invStatus, quoteStatus string
	var invCustomer, quoteCustomer sql.NullInt64
	var discountPct, vatBps int
	var feeAmount, lineSum, quoteTotal int64
	err = tx.QueryRowContext(ctx,
		`SELECT i.status, i.customer_id, i.discount_pct, i.fee_amount, i.vat_bps,
		        COALESCE((SELECT SUM(qty * unit_price) FROM invoice_lines
		                   WHERE invoice_id = i.id), 0),
		        q.status, q.customer_id, q.total
		   FROM invoices i, quotations q
		  WHERE i.id = ? AND q.id = ?`, req.InvoiceID, req.QuotationID,
	).Scan(&invStatus, &invCustomer, &discountPct, &feeAmount, &vatBps, &lineSum,
		&quoteStatus, &quoteCustomer, &quoteTotal)
	if errors.Is(err, sql.ErrNoRows) {
		return StorefrontRequest{}, ErrStorefrontState
	}
	if err != nil {
		return StorefrontRequest{}, fmt.Errorf("re-verify storefront conversion: %w", err)
	}
	if invStatus != InvoiceStatusDraft || discountPct != 0 || feeAmount != 0 ||
		!invCustomer.Valid || invCustomer.Int64 != req.CustomerID ||
		quoteStatus != QuotationStatusSaved ||
		!quoteCustomer.Valid || quoteCustomer.Int64 != req.CustomerID ||
		TotalsForVAT(money.Piaster(lineSum), 0, vatBps).Grand != money.Piaster(quoteTotal) {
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

// storefrontGuardQuerier is the read surface the linked-mutation
// guards need (satisfied by *sql.DB and *sql.Tx).
type storefrontGuardQuerier interface {
	QueryRowContext(ctx context.Context, query string, args ...any) *sql.Row
}

// guardStorefrontInvoice refuses generic mutation of an invoice
// linked to an unconverted storefront request: while priced, the
// invoice is the customer's approved quote in draft form — direct
// finalise/discount/customer/line edits would change what was
// approved (or finalise without approvals). The storefront flow
// itself never calls the guarded paths (conversion uses finaliseTx
// directly after re-verification). After conversion the invoice is
// finalised and the generic locks apply, so the guard passes.
func guardStorefrontInvoice(ctx context.Context, q storefrontGuardQuerier, invoiceID int64) error {
	var n int
	if err := q.QueryRowContext(ctx,
		`SELECT COUNT(*) FROM storefront_requests
		  WHERE invoice_id = ? AND status != ?`,
		invoiceID, StorefrontStatusConverted).Scan(&n); err != nil {
		return fmt.Errorf("check storefront-linked invoice: %w", err)
	}
	if n > 0 {
		return ErrStorefrontState
	}
	return nil
}

// guardStorefrontQuotation is guardStorefrontInvoice for the linked
// quotation: no direct convert/delete while the request is
// unconverted (conversion flips it inside ConvertStorefrontRequest).
func guardStorefrontQuotation(ctx context.Context, q storefrontGuardQuerier, quotationPublicID string, sc BranchScope) error {
	// Branch-scoped like the mutation itself: an out-of-branch
	// quotation reads as unlinked here and not-found there, so the
	// guard is not an existence oracle across branches.
	where := "q.public_id = ? AND r.status != ?"
	args := []any{quotationPublicID, StorefrontStatusConverted}
	if clause, cargs := BranchScopeClause(sc); clause != "" {
		where += " AND q." + clause
		args = append(args, cargs...)
	}
	var n int
	if err := q.QueryRowContext(ctx,
		`SELECT COUNT(*) FROM storefront_requests r
		   JOIN quotations q ON q.id = r.quotation_id
		  WHERE `+where, args...).Scan(&n); err != nil {
		return fmt.Errorf("check storefront-linked quotation: %w", err)
	}
	if n > 0 {
		return ErrStorefrontState
	}
	return nil
}
