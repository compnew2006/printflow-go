package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"strings"
	"time"

	"printflow-go/internal/money"
)

// Store admin (EgyPrint gap audit 2026-12-14; migration 074):
// banners, works (portfolio), FAQs, delivery zones, coupons and
// store settings behind the existing storefront.manage permission,
// rendered on the public shop page. Content is tenant-wide like
// org_settings (the shop URL names the tenant, not a branch).
// Products are not duplicated: the cart reuses pos_products.

var ErrStoreAdminNotFound = errors.New("عنصر المتجر غير موجود")

type StoreSettings struct {
	Announcement string
	HeroTitle    string
	HeroSubtitle string
	Open         bool
	MinOrder     money.Piaster
}

type StoreBanner struct {
	ID        int64
	PublicID  string
	Title     string
	Subtitle  string
	ImageURL  string
	LinkURL   string
	SortOrder int
	Active    bool
}

type StoreWork struct {
	ID          int64
	PublicID    string
	Title       string
	Category    string
	Description string
	ImageURL    string
	SortOrder   int
	Active      bool
}

type StoreFAQ struct {
	ID        int64
	PublicID  string
	Question  string
	Answer    string
	SortOrder int
	Active    bool
}

type StoreDeliveryZone struct {
	ID        int64
	PublicID  string
	Name      string
	Fee       money.Piaster
	ETAText   string
	SortOrder int
	Active    bool
}

// StoreCoupon: Value is a percent (1-100) for Kind "percent" and
// piasters for "fixed". MaxDiscount/MaxUses 0 = no cap/unlimited;
// empty StartsOn/EndsOn = unbounded (dates, inclusive).
type StoreCoupon struct {
	ID          int64
	PublicID    string
	Code        string
	Kind        string
	Value       int64
	MinSubtotal money.Piaster
	MaxDiscount money.Piaster
	StartsOn    string
	EndsOn      string
	MaxUses     int
	UsedCount   int
	Active      bool
}

const (
	CouponKindPercent = "percent"
	CouponKindFixed   = "fixed"
)

// NormalizeCouponCode is the one code normalisation (trim + upper),
// used at admin save and at public submit alike.
func NormalizeCouponCode(raw string) string {
	return strings.ToUpper(strings.TrimSpace(raw))
}

// CouponDiscount is the server-side coupon math: piasters only,
// percent rounds half-up (money.RoundHalfUp, the VAT/discount
// rounding), fixed never exceeds the subtotal, MaxDiscount caps a
// percent coupon. Every refusal is a customer-readable validation
// error; the caller never trusts a client-computed discount.
func CouponDiscount(c StoreCoupon, subtotal money.Piaster, now time.Time) (money.Piaster, error) {
	if !c.Active {
		return 0, validationErrorf("كود الخصم ده مش شغال دلوقتي")
	}
	today := now.Format("2006-01-02")
	if c.StartsOn != "" && today < c.StartsOn {
		return 0, validationErrorf("كود الخصم ده لسه ما بدأش")
	}
	if c.EndsOn != "" && today > c.EndsOn {
		return 0, validationErrorf("كود الخصم ده انتهت صلاحيته")
	}
	if c.MaxUses > 0 && c.UsedCount >= c.MaxUses {
		return 0, validationErrorf("كود الخصم ده خلصت مرات استخدامه")
	}
	if subtotal <= 0 {
		return 0, validationErrorf("كود الخصم بيشتغل على سلة فيها منتجات — ضيف منتج الأول")
	}
	if subtotal < c.MinSubtotal {
		return 0, validationErrorf("كود الخصم ده بيشتغل من %s جنيه", c.MinSubtotal.String())
	}
	var discount money.Piaster
	switch c.Kind {
	case CouponKindPercent:
		// Decomposed so a huge subtotal cannot overflow int64:
		// subtotal = 100q + r, discount = q*value + round(r*value/100).
		q, r := int64(subtotal)/100, int64(subtotal)%100
		discount = money.Piaster(q*c.Value + money.RoundHalfUp(r*c.Value, 100))
		if c.MaxDiscount > 0 && discount > c.MaxDiscount {
			discount = c.MaxDiscount
		}
	case CouponKindFixed:
		discount = money.Piaster(c.Value)
	default:
		return 0, validationErrorf("كود الخصم ده مش صحيح")
	}
	if discount > subtotal {
		discount = subtotal
	}
	if discount < 0 {
		discount = 0
	}
	return discount, nil
}

// --- validation helpers ---

func validStoreURL(raw string) bool {
	if raw == "" {
		return true
	}
	if strings.HasPrefix(raw, "/") {
		return !strings.HasPrefix(raw, "//")
	}
	u, err := url.Parse(raw)
	return err == nil && (u.Scheme == "http" || u.Scheme == "https") && u.Host != ""
}

func capStoreField(label, value string, max int) (string, error) {
	return cappedField(label, value, max)
}

func validateBanner(b *StoreBanner) error {
	var err error
	if b.Title, err = capStoreField("عنوان البانر", b.Title, 200); err != nil {
		return err
	}
	if b.Title == "" {
		return validationErrorf("عنوان البانر مطلوب")
	}
	if b.Subtitle, err = capStoreField("وصف البانر", b.Subtitle, 500); err != nil {
		return err
	}
	b.ImageURL = strings.TrimSpace(b.ImageURL)
	b.LinkURL = strings.TrimSpace(b.LinkURL)
	if len(b.ImageURL) > 500 || !validStoreURL(b.ImageURL) {
		return validationErrorf("رابط صورة البانر لازم يكون رابط http أو https صحيح")
	}
	if len(b.LinkURL) > 500 || !validStoreURL(b.LinkURL) {
		return validationErrorf("رابط البانر لازم يكون رابط صحيح أو مسار داخلي بيبدأ بـ /")
	}
	return nil
}

func validateWork(w *StoreWork) error {
	var err error
	if w.Title, err = capStoreField("عنوان العمل", w.Title, 200); err != nil {
		return err
	}
	if w.Title == "" {
		return validationErrorf("عنوان العمل مطلوب")
	}
	if w.Category, err = capStoreField("تصنيف العمل", w.Category, 100); err != nil {
		return err
	}
	if w.Description, err = capStoreField("وصف العمل", w.Description, 1000); err != nil {
		return err
	}
	w.ImageURL = strings.TrimSpace(w.ImageURL)
	if len(w.ImageURL) > 500 || !validStoreURL(w.ImageURL) {
		return validationErrorf("رابط صورة العمل لازم يكون رابط http أو https صحيح")
	}
	return nil
}

func validateFAQ(f *StoreFAQ) error {
	var err error
	if f.Question, err = capStoreField("السؤال", f.Question, 300); err != nil {
		return err
	}
	if f.Answer, err = capStoreField("الإجابة", f.Answer, 2000); err != nil {
		return err
	}
	if f.Question == "" || f.Answer == "" {
		return validationErrorf("السؤال والإجابة مطلوبين")
	}
	return nil
}

func validateZone(z *StoreDeliveryZone) error {
	var err error
	if z.Name, err = capStoreField("اسم منطقة التوصيل", z.Name, 100); err != nil {
		return err
	}
	if z.Name == "" {
		return validationErrorf("اسم منطقة التوصيل مطلوب")
	}
	if z.ETAText, err = capStoreField("مدة التوصيل", z.ETAText, 100); err != nil {
		return err
	}
	if z.Fee < 0 {
		return validationErrorf("رسوم التوصيل ما تنفعش تكون بالسالب")
	}
	return nil
}

func validateCoupon(c *StoreCoupon) error {
	c.Code = NormalizeCouponCode(c.Code)
	if len(c.Code) < 3 || len(c.Code) > 32 {
		return validationErrorf("كود الخصم لازم يكون من 3 لـ 32 حرف")
	}
	for _, r := range c.Code {
		if !(r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || r == '-' || r == '_') {
			return validationErrorf("كود الخصم حروف إنجليزية وأرقام و - و _ بس")
		}
	}
	switch c.Kind {
	case CouponKindPercent:
		if c.Value < 1 || c.Value > 100 {
			return validationErrorf("نسبة الخصم لازم تكون من 1 لـ 100")
		}
	case CouponKindFixed:
		if c.Value <= 0 {
			return validationErrorf("قيمة الخصم لازم تكون أكبر من صفر")
		}
	default:
		return validationErrorf("اختار نوع الخصم: نسبة أو مبلغ ثابت")
	}
	if c.MinSubtotal < 0 || c.MaxDiscount < 0 || c.MaxUses < 0 {
		return validationErrorf("قيم الكوبون ما تنفعش تكون بالسالب")
	}
	c.StartsOn = strings.TrimSpace(c.StartsOn)
	c.EndsOn = strings.TrimSpace(c.EndsOn)
	for _, d := range []string{c.StartsOn, c.EndsOn} {
		if d != "" {
			if _, err := time.Parse("2006-01-02", d); err != nil {
				return validationErrorf("تواريخ الكوبون لازم تكون تواريخ صحيحة")
			}
		}
	}
	if c.StartsOn != "" && c.EndsOn != "" && c.EndsOn < c.StartsOn {
		return validationErrorf("تاريخ انتهاء الكوبون قبل تاريخ بدايته")
	}
	return nil
}

// --- generic CRUD plumbing (one tx + activity row per mutation) ---

// storeAdminCreate inserts one row (insert runs inside the tx and
// returns the new id) and logs store_admin.create in the same tx.
func (s *Store) storeAdminCreate(ctx context.Context, actorID int64, entity string,
	insert func(tx *sql.Tx, publicID string) (int64, error)) (string, int64, error) {
	publicID, err := newPublicID()
	if err != nil {
		return "", 0, fmt.Errorf("generate store admin public id: %w", err)
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return "", 0, fmt.Errorf("begin store admin create: %w", err)
	}
	defer tx.Rollback()
	id, err := insert(tx, publicID)
	if err != nil {
		return "", 0, err
	}
	if err := s.logCreateTx(ctx, tx, actorID, "store_admin.create", entity, publicID, 1); err != nil {
		return "", 0, err
	}
	if err := tx.Commit(); err != nil {
		return "", 0, fmt.Errorf("commit store admin create: %w", err)
	}
	return publicID, id, nil
}

// storeAdminMutate runs one UPDATE/DELETE by public_id; zero rows is
// ErrStoreAdminNotFound. The activity row shares the transaction.
func (s *Store) storeAdminMutate(ctx context.Context, actorID int64, action, entity, publicID, query string, args ...any) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("begin store admin mutate: %w", err)
	}
	defer tx.Rollback()
	res, err := tx.ExecContext(ctx, query, args...)
	if err != nil {
		return fmt.Errorf("store admin %s: %w", action, err)
	}
	affected, err := res.RowsAffected()
	if err != nil {
		return fmt.Errorf("store admin %s rows: %w", action, err)
	}
	if affected == 0 {
		return ErrStoreAdminNotFound
	}
	if err := s.logCreateTx(ctx, tx, actorID, action, entity, publicID, 1); err != nil {
		return err
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("commit store admin mutate: %w", err)
	}
	return nil
}

func listStoreRows[T any](s *Store, ctx context.Context, query string,
	scan func(rows *sql.Rows) (T, error)) ([]T, error) {
	rows, err := s.db.QueryContext(ctx, query)
	if err != nil {
		return nil, fmt.Errorf("list store admin rows: %w", err)
	}
	defer rows.Close()
	var out []T
	for rows.Next() {
		row, err := scan(rows)
		if err != nil {
			return nil, fmt.Errorf("scan store admin row: %w", err)
		}
		out = append(out, row)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("list store admin rows: %w", err)
	}
	return out, nil
}

func publicOnlyClause(publicOnly bool) string {
	if publicOnly {
		return " WHERE active = 1"
	}
	return ""
}

// --- settings ---

func (s *Store) StoreSettings(ctx context.Context) (StoreSettings, error) {
	var st StoreSettings
	var open int
	var minOrder int64
	err := s.db.QueryRowContext(ctx,
		`SELECT announcement, hero_title, hero_subtitle, open, min_order
		   FROM store_settings WHERE id = 1`,
	).Scan(&st.Announcement, &st.HeroTitle, &st.HeroSubtitle, &open, &minOrder)
	if errors.Is(err, sql.ErrNoRows) {
		return StoreSettings{Open: true}, nil
	}
	if err != nil {
		return StoreSettings{}, fmt.Errorf("store settings: %w", err)
	}
	st.Open = open != 0
	st.MinOrder = money.Piaster(minOrder)
	return st, nil
}

func (s *Store) SaveStoreSettings(ctx context.Context, st StoreSettings, actorID int64) error {
	var err error
	if st.Announcement, err = capStoreField("شريط الإعلان", st.Announcement, 300); err != nil {
		return err
	}
	if st.HeroTitle, err = capStoreField("عنوان الواجهة", st.HeroTitle, 200); err != nil {
		return err
	}
	if st.HeroSubtitle, err = capStoreField("وصف الواجهة", st.HeroSubtitle, 500); err != nil {
		return err
	}
	if st.MinOrder < 0 {
		return validationErrorf("الحد الأدنى للطلب ما ينفعش يكون بالسالب")
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("begin save store settings: %w", err)
	}
	defer tx.Rollback()
	if _, err := tx.ExecContext(ctx,
		`INSERT INTO store_settings (id, announcement, hero_title, hero_subtitle, open, min_order, updated_at)
		 VALUES (1, ?, ?, ?, ?, ?, strftime('%Y-%m-%dT%H:%M:%fZ', 'now'))
		 ON CONFLICT(id) DO UPDATE SET announcement = excluded.announcement,
		   hero_title = excluded.hero_title, hero_subtitle = excluded.hero_subtitle,
		   open = excluded.open, min_order = excluded.min_order,
		   updated_at = excluded.updated_at`,
		st.Announcement, st.HeroTitle, st.HeroSubtitle, boolInt(st.Open), int64(st.MinOrder),
	); err != nil {
		return fmt.Errorf("save store settings: %w", err)
	}
	if err := s.logCreateTx(ctx, tx, actorID, "store_admin.settings", "store_settings", "1", 1); err != nil {
		return err
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("commit save store settings: %w", err)
	}
	return nil
}

// --- banners ---

func (s *Store) ListStoreBanners(ctx context.Context, publicOnly bool) ([]StoreBanner, error) {
	return listStoreRows(s, ctx,
		`SELECT id, public_id, title, subtitle, image_url, link_url, sort_order, active
		   FROM store_banners`+publicOnlyClause(publicOnly)+` ORDER BY sort_order, id`,
		func(rows *sql.Rows) (StoreBanner, error) {
			var b StoreBanner
			var active int
			err := rows.Scan(&b.ID, &b.PublicID, &b.Title, &b.Subtitle, &b.ImageURL, &b.LinkURL, &b.SortOrder, &active)
			b.Active = active != 0
			return b, err
		})
}

func (s *Store) CreateStoreBanner(ctx context.Context, b StoreBanner, actorID int64) (StoreBanner, error) {
	if err := validateBanner(&b); err != nil {
		return StoreBanner{}, err
	}
	publicID, id, err := s.storeAdminCreate(ctx, actorID, "store_banner",
		func(tx *sql.Tx, publicID string) (int64, error) {
			res, err := tx.ExecContext(ctx,
				`INSERT INTO store_banners (public_id, title, subtitle, image_url, link_url, sort_order, active)
				 VALUES (?, ?, ?, ?, ?, ?, ?)`,
				publicID, b.Title, b.Subtitle, b.ImageURL, b.LinkURL, b.SortOrder, boolInt(b.Active))
			if err != nil {
				return 0, fmt.Errorf("insert store banner: %w", err)
			}
			return res.LastInsertId()
		})
	if err != nil {
		return StoreBanner{}, err
	}
	b.PublicID, b.ID = publicID, id
	return b, nil
}

func (s *Store) UpdateStoreBanner(ctx context.Context, b StoreBanner, actorID int64) error {
	if err := validateBanner(&b); err != nil {
		return err
	}
	return s.storeAdminMutate(ctx, actorID, "store_admin.update", "store_banner", b.PublicID,
		`UPDATE store_banners SET title = ?, subtitle = ?, image_url = ?, link_url = ?,
		   sort_order = ?, active = ? WHERE public_id = ?`,
		b.Title, b.Subtitle, b.ImageURL, b.LinkURL, b.SortOrder, boolInt(b.Active), b.PublicID)
}

func (s *Store) DeleteStoreBanner(ctx context.Context, publicID string, actorID int64) error {
	return s.storeAdminMutate(ctx, actorID, "store_admin.delete", "store_banner", publicID,
		`DELETE FROM store_banners WHERE public_id = ?`, publicID)
}

// --- works ---

func (s *Store) ListStoreWorks(ctx context.Context, publicOnly bool) ([]StoreWork, error) {
	return listStoreRows(s, ctx,
		`SELECT id, public_id, title, category, description, image_url, sort_order, active
		   FROM store_works`+publicOnlyClause(publicOnly)+` ORDER BY sort_order, id`,
		func(rows *sql.Rows) (StoreWork, error) {
			var w StoreWork
			var active int
			err := rows.Scan(&w.ID, &w.PublicID, &w.Title, &w.Category, &w.Description, &w.ImageURL, &w.SortOrder, &active)
			w.Active = active != 0
			return w, err
		})
}

func (s *Store) CreateStoreWork(ctx context.Context, w StoreWork, actorID int64) (StoreWork, error) {
	if err := validateWork(&w); err != nil {
		return StoreWork{}, err
	}
	publicID, id, err := s.storeAdminCreate(ctx, actorID, "store_work",
		func(tx *sql.Tx, publicID string) (int64, error) {
			res, err := tx.ExecContext(ctx,
				`INSERT INTO store_works (public_id, title, category, description, image_url, sort_order, active)
				 VALUES (?, ?, ?, ?, ?, ?, ?)`,
				publicID, w.Title, w.Category, w.Description, w.ImageURL, w.SortOrder, boolInt(w.Active))
			if err != nil {
				return 0, fmt.Errorf("insert store work: %w", err)
			}
			return res.LastInsertId()
		})
	if err != nil {
		return StoreWork{}, err
	}
	w.PublicID, w.ID = publicID, id
	return w, nil
}

func (s *Store) UpdateStoreWork(ctx context.Context, w StoreWork, actorID int64) error {
	if err := validateWork(&w); err != nil {
		return err
	}
	return s.storeAdminMutate(ctx, actorID, "store_admin.update", "store_work", w.PublicID,
		`UPDATE store_works SET title = ?, category = ?, description = ?, image_url = ?,
		   sort_order = ?, active = ? WHERE public_id = ?`,
		w.Title, w.Category, w.Description, w.ImageURL, w.SortOrder, boolInt(w.Active), w.PublicID)
}

func (s *Store) DeleteStoreWork(ctx context.Context, publicID string, actorID int64) error {
	return s.storeAdminMutate(ctx, actorID, "store_admin.delete", "store_work", publicID,
		`DELETE FROM store_works WHERE public_id = ?`, publicID)
}

// --- FAQs ---

func (s *Store) ListStoreFAQs(ctx context.Context, publicOnly bool) ([]StoreFAQ, error) {
	return listStoreRows(s, ctx,
		`SELECT id, public_id, question, answer, sort_order, active
		   FROM store_faqs`+publicOnlyClause(publicOnly)+` ORDER BY sort_order, id`,
		func(rows *sql.Rows) (StoreFAQ, error) {
			var f StoreFAQ
			var active int
			err := rows.Scan(&f.ID, &f.PublicID, &f.Question, &f.Answer, &f.SortOrder, &active)
			f.Active = active != 0
			return f, err
		})
}

func (s *Store) CreateStoreFAQ(ctx context.Context, f StoreFAQ, actorID int64) (StoreFAQ, error) {
	if err := validateFAQ(&f); err != nil {
		return StoreFAQ{}, err
	}
	publicID, id, err := s.storeAdminCreate(ctx, actorID, "store_faq",
		func(tx *sql.Tx, publicID string) (int64, error) {
			res, err := tx.ExecContext(ctx,
				`INSERT INTO store_faqs (public_id, question, answer, sort_order, active)
				 VALUES (?, ?, ?, ?, ?)`,
				publicID, f.Question, f.Answer, f.SortOrder, boolInt(f.Active))
			if err != nil {
				return 0, fmt.Errorf("insert store faq: %w", err)
			}
			return res.LastInsertId()
		})
	if err != nil {
		return StoreFAQ{}, err
	}
	f.PublicID, f.ID = publicID, id
	return f, nil
}

func (s *Store) UpdateStoreFAQ(ctx context.Context, f StoreFAQ, actorID int64) error {
	if err := validateFAQ(&f); err != nil {
		return err
	}
	return s.storeAdminMutate(ctx, actorID, "store_admin.update", "store_faq", f.PublicID,
		`UPDATE store_faqs SET question = ?, answer = ?, sort_order = ?, active = ?
		  WHERE public_id = ?`,
		f.Question, f.Answer, f.SortOrder, boolInt(f.Active), f.PublicID)
}

func (s *Store) DeleteStoreFAQ(ctx context.Context, publicID string, actorID int64) error {
	return s.storeAdminMutate(ctx, actorID, "store_admin.delete", "store_faq", publicID,
		`DELETE FROM store_faqs WHERE public_id = ?`, publicID)
}

// --- delivery zones ---

func (s *Store) ListStoreDeliveryZones(ctx context.Context, publicOnly bool) ([]StoreDeliveryZone, error) {
	return listStoreRows(s, ctx,
		`SELECT id, public_id, name, fee, eta_text, sort_order, active
		   FROM store_delivery_zones`+publicOnlyClause(publicOnly)+` ORDER BY sort_order, id`,
		func(rows *sql.Rows) (StoreDeliveryZone, error) {
			var z StoreDeliveryZone
			var fee int64
			var active int
			err := rows.Scan(&z.ID, &z.PublicID, &z.Name, &fee, &z.ETAText, &z.SortOrder, &active)
			z.Fee = money.Piaster(fee)
			z.Active = active != 0
			return z, err
		})
}

func (s *Store) CreateStoreDeliveryZone(ctx context.Context, z StoreDeliveryZone, actorID int64) (StoreDeliveryZone, error) {
	if err := validateZone(&z); err != nil {
		return StoreDeliveryZone{}, err
	}
	publicID, id, err := s.storeAdminCreate(ctx, actorID, "store_delivery_zone",
		func(tx *sql.Tx, publicID string) (int64, error) {
			res, err := tx.ExecContext(ctx,
				`INSERT INTO store_delivery_zones (public_id, name, fee, eta_text, sort_order, active)
				 VALUES (?, ?, ?, ?, ?, ?)`,
				publicID, z.Name, int64(z.Fee), z.ETAText, z.SortOrder, boolInt(z.Active))
			if err != nil {
				return 0, fmt.Errorf("insert store delivery zone: %w", err)
			}
			return res.LastInsertId()
		})
	if err != nil {
		return StoreDeliveryZone{}, err
	}
	z.PublicID, z.ID = publicID, id
	return z, nil
}

func (s *Store) UpdateStoreDeliveryZone(ctx context.Context, z StoreDeliveryZone, actorID int64) error {
	if err := validateZone(&z); err != nil {
		return err
	}
	return s.storeAdminMutate(ctx, actorID, "store_admin.update", "store_delivery_zone", z.PublicID,
		`UPDATE store_delivery_zones SET name = ?, fee = ?, eta_text = ?, sort_order = ?, active = ?
		  WHERE public_id = ?`,
		z.Name, int64(z.Fee), z.ETAText, z.SortOrder, boolInt(z.Active), z.PublicID)
}

func (s *Store) DeleteStoreDeliveryZone(ctx context.Context, publicID string, actorID int64) error {
	return s.storeAdminMutate(ctx, actorID, "store_admin.delete", "store_delivery_zone", publicID,
		`DELETE FROM store_delivery_zones WHERE public_id = ?`, publicID)
}

// --- coupons ---

func scanCoupon(rows *sql.Rows) (StoreCoupon, error) {
	var c StoreCoupon
	var minSubtotal, maxDiscount int64
	var active int
	err := rows.Scan(&c.ID, &c.PublicID, &c.Code, &c.Kind, &c.Value, &minSubtotal,
		&maxDiscount, &c.StartsOn, &c.EndsOn, &c.MaxUses, &c.UsedCount, &active)
	c.MinSubtotal = money.Piaster(minSubtotal)
	c.MaxDiscount = money.Piaster(maxDiscount)
	c.Active = active != 0
	return c, err
}

const couponColumns = `id, public_id, code, kind, value, min_subtotal, max_discount,
	starts_on, ends_on, max_uses, used_count, active`

// ListStoreCoupons is admin-only data (codes are secrets until
// shared) — there is deliberately no public coupon listing.
func (s *Store) ListStoreCoupons(ctx context.Context) ([]StoreCoupon, error) {
	return listStoreRows(s, ctx,
		`SELECT `+couponColumns+` FROM store_coupons ORDER BY id`, scanCoupon)
}

func (s *Store) CreateStoreCoupon(ctx context.Context, c StoreCoupon, actorID int64) (StoreCoupon, error) {
	if err := validateCoupon(&c); err != nil {
		return StoreCoupon{}, err
	}
	publicID, id, err := s.storeAdminCreate(ctx, actorID, "store_coupon",
		func(tx *sql.Tx, publicID string) (int64, error) {
			var dup int
			if err := tx.QueryRowContext(ctx,
				`SELECT COUNT(*) FROM store_coupons WHERE code = ?`, c.Code).Scan(&dup); err != nil {
				return 0, fmt.Errorf("check duplicate coupon: %w", err)
			}
			if dup > 0 {
				return 0, validationErrorf("كود الخصم ده موجود قبل كده")
			}
			res, err := tx.ExecContext(ctx,
				`INSERT INTO store_coupons (public_id, code, kind, value, min_subtotal,
				   max_discount, starts_on, ends_on, max_uses, active)
				 VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
				publicID, c.Code, c.Kind, c.Value, int64(c.MinSubtotal), int64(c.MaxDiscount),
				c.StartsOn, c.EndsOn, c.MaxUses, boolInt(c.Active))
			if err != nil {
				return 0, fmt.Errorf("insert store coupon: %w", err)
			}
			return res.LastInsertId()
		})
	if err != nil {
		return StoreCoupon{}, err
	}
	c.PublicID, c.ID = publicID, id
	return c, nil
}

// UpdateStoreCoupon never touches used_count: editing a coupon must
// not reset its consumption.
func (s *Store) UpdateStoreCoupon(ctx context.Context, c StoreCoupon, actorID int64) error {
	if err := validateCoupon(&c); err != nil {
		return err
	}
	var dup int
	if err := s.db.QueryRowContext(ctx,
		`SELECT COUNT(*) FROM store_coupons WHERE code = ? AND public_id != ?`,
		c.Code, c.PublicID).Scan(&dup); err != nil {
		return fmt.Errorf("check duplicate coupon: %w", err)
	}
	if dup > 0 {
		return validationErrorf("كود الخصم ده موجود قبل كده")
	}
	return s.storeAdminMutate(ctx, actorID, "store_admin.update", "store_coupon", c.PublicID,
		`UPDATE store_coupons SET code = ?, kind = ?, value = ?, min_subtotal = ?,
		   max_discount = ?, starts_on = ?, ends_on = ?, max_uses = ?, active = ?
		  WHERE public_id = ?`,
		c.Code, c.Kind, c.Value, int64(c.MinSubtotal), int64(c.MaxDiscount),
		c.StartsOn, c.EndsOn, c.MaxUses, boolInt(c.Active), c.PublicID)
}

func (s *Store) DeleteStoreCoupon(ctx context.Context, publicID string, actorID int64) error {
	return s.storeAdminMutate(ctx, actorID, "store_admin.delete", "store_coupon", publicID,
		`DELETE FROM store_coupons WHERE public_id = ?`, publicID)
}

// --- cart (pos_products, unit kind) ---

// CartItemInput is one client-claimed cart line: product + qty only.
// Name and price always resolve server-side from pos_products.
type CartItemInput struct {
	ProductPublicID string
	Qty             int
}

// CartLine is one resolved cart line (also the request snapshot row).
type CartLine struct {
	PublicID  string        `json:"public_id"`
	Name      string        `json:"name"`
	Qty       int           `json:"qty"`
	UnitPrice money.Piaster `json:"unit_price"`
}

// LineTotal is qty x unit price, piasters.
func (l CartLine) LineTotal() money.Piaster { return money.Piaster(int64(l.Qty) * int64(l.UnitPrice)) }

const (
	MaxCartLines   = 20
	MaxCartLineQty = 100000
)

type cartQuerier interface {
	QueryRowContext(ctx context.Context, query string, args ...any) *sql.Row
}

// resolveCartLines validates and prices cart claims against
// pos_products (active, unit kind — area/linear need dimensions and
// stay a custom request). Duplicate products merge into one line.
func resolveCartLines(ctx context.Context, q cartQuerier, items []CartItemInput) ([]CartLine, money.Piaster, error) {
	if len(items) > MaxCartLines {
		return nil, 0, validationErrorf("السلة فيها منتجات كتير — اختصرها شوية")
	}
	merged := map[string]int{}
	var order []string
	for _, item := range items {
		id := strings.TrimSpace(item.ProductPublicID)
		if id == "" || item.Qty < 1 || item.Qty > MaxCartLineQty {
			return nil, 0, validationErrorf("كمية منتج في السلة مش صحيحة")
		}
		if _, seen := merged[id]; !seen {
			order = append(order, id)
		}
		merged[id] += item.Qty
		if merged[id] > MaxCartLineQty {
			return nil, 0, validationErrorf("كمية منتج في السلة مش صحيحة")
		}
	}
	var lines []CartLine
	var subtotal money.Piaster
	for _, id := range order {
		var name string
		var price int64
		err := q.QueryRowContext(ctx,
			`SELECT name, price FROM pos_products
			  WHERE public_id = ? AND active = 1 AND kind = ?`, id, POSProductUnit,
		).Scan(&name, &price)
		if errors.Is(err, sql.ErrNoRows) {
			return nil, 0, validationErrorf("في منتج في السلة مش متاح دلوقتي — حدّث الصفحة وحاول تاني")
		}
		if err != nil {
			return nil, 0, fmt.Errorf("resolve cart product: %w", err)
		}
		if price > 0 && int64(merged[id]) > (1<<62)/price {
			return nil, 0, validationErrorf("إجمالي السلة كبير زيادة عن اللازم")
		}
		line := CartLine{PublicID: id, Name: name, Qty: merged[id], UnitPrice: money.Piaster(price)}
		lines = append(lines, line)
		subtotal += line.LineTotal()
		if subtotal > 1_000_000_000_000 {
			return nil, 0, validationErrorf("إجمالي السلة كبير زيادة عن اللازم")
		}
	}
	return lines, subtotal, nil
}

// ResolveCart prices cart claims for display (the shop page cart).
func (s *Store) ResolveCart(ctx context.Context, items []CartItemInput) ([]CartLine, money.Piaster, error) {
	return resolveCartLines(ctx, s.db, items)
}

// StorefrontProducts lists the public product grid: active unit
// pos_products, deduped by name+price across branches (the shop is
// tenant-wide; the same product in two branches is one card).
func (s *Store) StorefrontProducts(ctx context.Context) ([]POSProduct, error) {
	rows, err := s.db.QueryContext(ctx,
		`SELECT public_id, name, price, category FROM pos_products
		  WHERE active = 1 AND kind = ? ORDER BY category, name, id`, POSProductUnit)
	if err != nil {
		return nil, fmt.Errorf("list storefront products: %w", err)
	}
	defer rows.Close()
	seen := map[string]bool{}
	var out []POSProduct
	for rows.Next() {
		var p POSProduct
		var price int64
		if err := rows.Scan(&p.PublicID, &p.Name, &price, &p.Category); err != nil {
			return nil, fmt.Errorf("scan storefront product: %w", err)
		}
		p.Price, p.Kind, p.Active, p.Source = money.Piaster(price), POSProductUnit, true, POSSourceProduct
		key := p.Name + "\x00" + fmt.Sprint(price)
		if seen[key] {
			continue
		}
		seen[key] = true
		out = append(out, p)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("list storefront products: %w", err)
	}
	return out, nil
}

// cartSnapshotJSON encodes resolved lines for the request row.
func cartSnapshotJSON(lines []CartLine) string {
	if len(lines) == 0 {
		return ""
	}
	raw, err := json.Marshal(lines)
	if err != nil {
		return ""
	}
	return string(raw)
}

func parseCartSnapshot(raw string) []CartLine {
	if raw == "" {
		return nil
	}
	var lines []CartLine
	if err := json.Unmarshal([]byte(raw), &lines); err != nil {
		return nil
	}
	return lines
}

// couponByCodeTx resolves a normalised code inside the caller's
// transaction (the submit tx, so the used_count check and the
// guarded increment serialise against concurrent submits).
func couponByCodeTx(ctx context.Context, tx *sql.Tx, code string) (StoreCoupon, error) {
	rows, err := tx.QueryContext(ctx,
		`SELECT `+couponColumns+` FROM store_coupons WHERE code = ?`, code)
	if err != nil {
		return StoreCoupon{}, fmt.Errorf("look up coupon: %w", err)
	}
	defer rows.Close()
	if !rows.Next() {
		if err := rows.Err(); err != nil {
			return StoreCoupon{}, fmt.Errorf("look up coupon: %w", err)
		}
		return StoreCoupon{}, ErrStoreAdminNotFound
	}
	return scanCoupon(rows)
}

// SetPOSProductCategory assigns a storefront category to a product
// (store admin; POS itself ignores the column).
func (s *Store) SetPOSProductCategory(ctx context.Context, publicID, category string, actorID int64) error {
	category, err := capStoreField("تصنيف المنتج", category, 100)
	if err != nil {
		return err
	}
	return s.storeAdminMutate(ctx, actorID, "store_admin.update", "pos_product", publicID,
		`UPDATE pos_products SET category = ? WHERE public_id = ?`, category, publicID)
}
