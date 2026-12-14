package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"unicode/utf8"
)

// OrgSettings is the tenant's shop identity (migration 050): shown on
// invoice view/print, the public storefront and the customer portal.
// Empty fields are unset and surfaces hide them. HasLogo reports a
// stored logo blob; the bytes themselves load via OrgLogo so page
// renders never drag the blob along.
type OrgSettings struct {
	Name      string
	TaxNumber string
	Phone     string
	Mobile    string
	Address   string
	HasLogo   bool
	// Finance identity (migration 051): VAT rate in basis points
	// (1400 = 14%), base currency code and its display symbol.
	VATBps         int
	BaseCurrency   string
	CurrencySymbol string
}

// Finance defaults: Egypt 14% / EGP / جنيه, applied when no row or a
// legacy caller saves identity fields only.
const (
	DefaultVATBps         = 1400
	DefaultBaseCurrency   = "EGP"
	DefaultCurrencySymbol = "جنيه"
)

// OrgSettings returns the singleton settings row (empty defaults
// before the first save — migration 050 seeds the row).
func (s *Store) OrgSettings(ctx context.Context) (OrgSettings, error) {
	var o OrgSettings
	var logoLen sql.NullInt64
	err := s.db.QueryRowContext(ctx,
		`SELECT name, tax_number, phone, mobile, address, LENGTH(logo),
		        vat_bps, base_currency, currency_symbol
		 FROM org_settings WHERE id = 1`,
	).Scan(&o.Name, &o.TaxNumber, &o.Phone, &o.Mobile, &o.Address, &logoLen,
		&o.VATBps, &o.BaseCurrency, &o.CurrencySymbol)
	if errors.Is(err, sql.ErrNoRows) {
		return OrgSettings{VATBps: DefaultVATBps, BaseCurrency: DefaultBaseCurrency, CurrencySymbol: DefaultCurrencySymbol}, nil
	}
	if err != nil {
		return OrgSettings{}, fmt.Errorf("org settings: %w", err)
	}
	o.HasLogo = logoLen.Valid && logoLen.Int64 > 0
	return o, nil
}

func validateOrgSettings(o OrgSettings) error {
	for _, f := range []struct {
		label string
		value string
		max   int
	}{
		{"اسم المنظمة", o.Name, 200},
		{"الرقم الضريبي", o.TaxNumber, 50},
		{"التليفون", o.Phone, 30},
		{"الموبايل", o.Mobile, 30},
		{"العنوان", o.Address, 500},
	} {
		if utf8.RuneCountInString(f.value) > f.max {
			return validationErrorf("%s طويل زيادة عن اللازم", f.label)
		}
	}
	if o.VATBps < 0 || o.VATBps > 10000 {
		return validationErrorf("نسبة ضريبة القيمة المضافة لازم تكون من 0 لـ 100")
	}
	if len(o.BaseCurrency) < 3 || len(o.BaseCurrency) > 5 {
		return validationErrorf("كود العملة الأساسية لازم يكون 3 حروف زي EGP أو SAR أو USD")
	}
	for _, r := range o.BaseCurrency {
		if r < 'A' || r > 'Z' {
			return validationErrorf("كود العملة الأساسية لازم يكون حروف إنجليزية زي EGP أو SAR أو USD")
		}
	}
	if o.CurrencySymbol == "" || utf8.RuneCountInString(o.CurrencySymbol) > 10 {
		return validationErrorf("رمز العملة مطلوب وقصير — زي جنيه أو ريال أو $")
	}
	return nil
}

// SaveOrgSettings persists the identity fields (logo untouched) and
// logs org_settings.update in the same transaction. Changing the
// base currency is refused once multi-currency data exists
// (additional currencies, or any invoice/payment in a foreign
// currency): every snapshot rate and base amount already stored is
// denominated in the old base, so relabelling it would silently
// revalue the books. Symbol/VAT/identity changes stay free.
func (s *Store) SaveOrgSettings(ctx context.Context, o OrgSettings, actorID int64) error {
	o.Name = strings.TrimSpace(o.Name)
	o.TaxNumber = strings.TrimSpace(o.TaxNumber)
	o.Phone = strings.TrimSpace(o.Phone)
	o.Mobile = strings.TrimSpace(o.Mobile)
	o.Address = strings.TrimSpace(o.Address)
	// Legacy identity-only save (all finance fields zero): keep the
	// stored finance identity instead of zeroing the VAT rate.
	if o.VATBps == 0 && o.BaseCurrency == "" && o.CurrencySymbol == "" {
		if cur, err := s.OrgSettings(ctx); err == nil {
			o.VATBps, o.BaseCurrency, o.CurrencySymbol = cur.VATBps, cur.BaseCurrency, cur.CurrencySymbol
		}
	}
	o.BaseCurrency = strings.ToUpper(strings.TrimSpace(o.BaseCurrency))
	o.CurrencySymbol = strings.TrimSpace(o.CurrencySymbol)
	if err := validateOrgSettings(o); err != nil {
		return err
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("begin save org settings: %w", err)
	}
	defer tx.Rollback()
	storedBase := DefaultBaseCurrency
	err = tx.QueryRowContext(ctx,
		`SELECT base_currency FROM org_settings WHERE id = 1`).Scan(&storedBase)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return fmt.Errorf("read stored base currency: %w", err)
	}
	if o.BaseCurrency != storedBase {
		var foreign int
		if err := tx.QueryRowContext(ctx,
			`SELECT (SELECT COUNT(*) FROM currencies)
			      + (SELECT COUNT(*) FROM invoices WHERE currency_code <> '')
			      + (SELECT COUNT(*) FROM payments WHERE currency_code <> '')`,
		).Scan(&foreign); err != nil {
			return fmt.Errorf("check multi-currency data: %w", err)
		}
		if foreign > 0 {
			return validationErrorf("ماينفعش تغير العملة الأساسية من %s بعد ما سجلت عملات أو فواتير أو مدفوعات بعملة تانية — كل الأسعار المسجلة محسوبة عليها", storedBase)
		}
	}
	if _, err := tx.ExecContext(ctx,
		`INSERT INTO org_settings (id, name, tax_number, phone, mobile, address, vat_bps, base_currency, currency_symbol)
		 VALUES (1, ?, ?, ?, ?, ?, ?, ?, ?)
		 ON CONFLICT(id) DO UPDATE SET name = excluded.name,
		   tax_number = excluded.tax_number, phone = excluded.phone,
		   mobile = excluded.mobile, address = excluded.address,
		   vat_bps = excluded.vat_bps, base_currency = excluded.base_currency,
		   currency_symbol = excluded.currency_symbol,
		   updated_at = strftime('%Y-%m-%dT%H:%M:%fZ', 'now')`,
		o.Name, o.TaxNumber, o.Phone, o.Mobile, o.Address, o.VATBps, o.BaseCurrency, o.CurrencySymbol,
	); err != nil {
		return fmt.Errorf("save org settings: %w", err)
	}
	if err := s.LogTx(ctx, tx, actorID, "org_settings.update", "org_settings", "1", 1); err != nil {
		return err
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("commit org settings: %w", err)
	}
	return nil
}

// SaveOrgLogo stores the validated logo blob (PNG/JPG only — the
// handler magic-checks via internal/upload and caps the size).
func (s *Store) SaveOrgLogo(ctx context.Context, data []byte, contentType string, actorID int64) error {
	if len(data) == 0 || (contentType != "image/png" && contentType != "image/jpeg") {
		return validationErrorf("الشعار لازم يكون صورة PNG أو JPG")
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("begin save org logo: %w", err)
	}
	defer tx.Rollback()
	if _, err := tx.ExecContext(ctx,
		`INSERT INTO org_settings (id, logo, logo_type) VALUES (1, ?, ?)
		 ON CONFLICT(id) DO UPDATE SET logo = excluded.logo,
		   logo_type = excluded.logo_type,
		   updated_at = strftime('%Y-%m-%dT%H:%M:%fZ', 'now')`,
		data, contentType,
	); err != nil {
		return fmt.Errorf("save org logo: %w", err)
	}
	if err := s.LogTx(ctx, tx, actorID, "org_settings.logo", "org_settings", "1", 1); err != nil {
		return err
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("commit org logo: %w", err)
	}
	return nil
}

// OrgLogo returns the logo bytes + content type, or ErrUploadNotFound
// when no logo is set.
func (s *Store) OrgLogo(ctx context.Context) ([]byte, string, error) {
	var data []byte
	var ct string
	err := s.db.QueryRowContext(ctx,
		`SELECT logo, logo_type FROM org_settings WHERE id = 1`,
	).Scan(&data, &ct)
	if errors.Is(err, sql.ErrNoRows) || len(data) == 0 {
		return nil, "", ErrUploadNotFound
	}
	if err != nil {
		return nil, "", fmt.Errorf("org logo: %w", err)
	}
	return data, ct, nil
}
