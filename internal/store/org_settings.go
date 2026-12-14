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
}

// OrgSettings returns the singleton settings row (empty defaults
// before the first save — migration 050 seeds the row).
func (s *Store) OrgSettings(ctx context.Context) (OrgSettings, error) {
	var o OrgSettings
	var logoLen sql.NullInt64
	err := s.db.QueryRowContext(ctx,
		`SELECT name, tax_number, phone, mobile, address, LENGTH(logo)
		 FROM org_settings WHERE id = 1`,
	).Scan(&o.Name, &o.TaxNumber, &o.Phone, &o.Mobile, &o.Address, &logoLen)
	if errors.Is(err, sql.ErrNoRows) {
		return OrgSettings{}, nil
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
	return nil
}

// SaveOrgSettings persists the identity fields (logo untouched) and
// logs org_settings.update in the same transaction.
func (s *Store) SaveOrgSettings(ctx context.Context, o OrgSettings, actorID int64) error {
	o.Name = strings.TrimSpace(o.Name)
	o.TaxNumber = strings.TrimSpace(o.TaxNumber)
	o.Phone = strings.TrimSpace(o.Phone)
	o.Mobile = strings.TrimSpace(o.Mobile)
	o.Address = strings.TrimSpace(o.Address)
	if err := validateOrgSettings(o); err != nil {
		return err
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("begin save org settings: %w", err)
	}
	defer tx.Rollback()
	if _, err := tx.ExecContext(ctx,
		`INSERT INTO org_settings (id, name, tax_number, phone, mobile, address)
		 VALUES (1, ?, ?, ?, ?, ?)
		 ON CONFLICT(id) DO UPDATE SET name = excluded.name,
		   tax_number = excluded.tax_number, phone = excluded.phone,
		   mobile = excluded.mobile, address = excluded.address,
		   updated_at = strftime('%Y-%m-%dT%H:%M:%fZ', 'now')`,
		o.Name, o.TaxNumber, o.Phone, o.Mobile, o.Address,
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
