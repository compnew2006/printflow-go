package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"

	"printflow-go/internal/money"
)

// Upload link rows (Stage 8, Task 35; migration 029). The file bytes
// live on disk under the tenant uploads dir with a random stored_name
// (upload.Store); this row is the file's only address — handlers serve
// and delete by public_id, never by stored_name. size_bytes is a
// display cache only; quota decisions measure real disk bytes
// (limits.CheckStorage).
//
// Create and delete write their activity row in the same transaction
// (LogTx policy: an action is never silently unaudited). The handler
// owns the file side: it stores the file before CreateUpload and
// removes it again if CreateUpload fails (no orphans), and on delete
// removes the file first, then calls DeleteUpload — if the row
// delete fails the request is retryable (a missing file is ignored)
// and quota, measured from disk, drops as soon as the file is gone.

const (
	UploadKindDieCut = "die_cut"
	UploadKindPhoto  = "photo"
)

// ErrUploadNotFound marks an unknown upload public_id.
var ErrUploadNotFound = errors.New("upload not found")

// Upload is one uploads row. OrderID/InvoiceID/PaperID are 0 when the
// column is NULL (die-cut rows carry order + maybe invoice; photo
// rows carry paper).
type Upload struct {
	ID           int64
	PublicID     string
	Kind         string
	StoredName   string
	OriginalName string
	Ext          string
	SizeBytes    int64
	OrderID      int64
	InvoiceID    int64
	PaperID      int64
	BranchID     int64
	CreatedBy    int64
	CreatedAt    string
}

// CreateUpload inserts the link row for an already-stored file and
// logs upload.create in the same transaction. It returns the row with
// its generated public_id.
func (s *Store) CreateUpload(ctx context.Context, up Upload) (Upload, error) {
	publicID, err := newPublicID()
	if err != nil {
		return Upload{}, fmt.Errorf("generate upload public id: %w", err)
	}
	up.PublicID = publicID
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return Upload{}, fmt.Errorf("begin create upload: %w", err)
	}
	defer tx.Rollback()
	res, err := tx.ExecContext(ctx,
		`INSERT INTO uploads (public_id, kind, stored_name, original_name, ext, size_bytes,
		                      order_id, invoice_id, paper_id, branch_id, created_by)
		 VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		up.PublicID, up.Kind, up.StoredName, up.OriginalName, up.Ext, up.SizeBytes,
		nullID(up.OrderID), nullID(up.InvoiceID), nullID(up.PaperID), up.BranchID, up.CreatedBy,
	)
	if err != nil {
		return Upload{}, fmt.Errorf("insert upload: %w", err)
	}
	if up.ID, err = res.LastInsertId(); err != nil {
		return Upload{}, fmt.Errorf("upload id: %w", err)
	}
	if err := s.LogTx(ctx, tx, up.CreatedBy, "upload.create", "uploads", up.PublicID, up.BranchID); err != nil {
		return Upload{}, err
	}
	if err := tx.Commit(); err != nil {
		return Upload{}, fmt.Errorf("commit create upload: %w", err)
	}
	return up, nil
}

// UploadByPublicID returns the upload row for publicID, or
// ErrUploadNotFound. Branch scoping is the caller's check (the
// download handler folds other-branch into the same generic 404 as
// unknown, so it needs the row's branch first).
func (s *Store) UploadByPublicID(ctx context.Context, publicID string) (Upload, error) {
	row := s.db.QueryRowContext(ctx, uploadSelect+` WHERE public_id = ?`, publicID)
	up, err := scanUpload(row)
	if errors.Is(err, sql.ErrNoRows) {
		return Upload{}, ErrUploadNotFound
	}
	if err != nil {
		return Upload{}, fmt.Errorf("upload by public id: %w", err)
	}
	return up, nil
}

// ListUploadsForOrder returns an order's die-cut files, newest first.
func (s *Store) ListUploadsForOrder(ctx context.Context, orderID int64) ([]Upload, error) {
	return s.listUploads(ctx, ` WHERE order_id = ? ORDER BY id DESC`, orderID)
}

// ListPhotoUploads returns every catalog photo, newest first, in
// one query — the catalog page groups them by PaperID instead of
// querying once per paper.
func (s *Store) ListPhotoUploads(ctx context.Context) ([]Upload, error) {
	return s.listUploads(ctx, ` WHERE kind = ? AND paper_id IS NOT NULL ORDER BY id DESC`, UploadKindPhoto)
}

func (s *Store) listUploads(ctx context.Context, where string, args ...any) ([]Upload, error) {
	rows, err := s.db.QueryContext(ctx, uploadSelect+where, args...)
	if err != nil {
		return nil, fmt.Errorf("list uploads: %w", err)
	}
	defer rows.Close()
	var uploads []Upload
	for rows.Next() {
		up, err := scanUpload(rows)
		if err != nil {
			return nil, fmt.Errorf("scan upload: %w", err)
		}
		uploads = append(uploads, up)
	}
	return uploads, rows.Err()
}

// DeleteUpload removes the link row and logs upload.delete in one
// transaction. The caller removes the file from disk first (see the
// package comment): quota is measured from disk, so the delete
// frees space as soon as the file is gone, and a failed row delete
// is retryable.
func (s *Store) DeleteUpload(ctx context.Context, up Upload, byUser int64) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("begin delete upload: %w", err)
	}
	defer tx.Rollback()
	res, err := tx.ExecContext(ctx, `DELETE FROM uploads WHERE id = ?`, up.ID)
	if err != nil {
		return fmt.Errorf("delete upload: %w", err)
	}
	if n, err := res.RowsAffected(); err != nil || n == 0 {
		if err != nil {
			return fmt.Errorf("delete upload rows: %w", err)
		}
		return ErrUploadNotFound
	}
	if err := s.LogTx(ctx, tx, byUser, "upload.delete", "uploads", up.PublicID, up.BranchID); err != nil {
		return err
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("commit delete upload: %w", err)
	}
	return nil
}

// OrderRef is the die-cut target resolution: the order's row id, its
// invoice id (0 when the order has none) and its branch.
type OrderRef struct {
	ID        int64
	InvoiceID int64
	BranchID  int64
}

// OrderRefByPublicID resolves a work order public_id for the die-cut
// endpoints, or sql.ErrNoRows when unknown. Branch scoping (other
// branch reads exactly like unknown) is the caller's check.
func (s *Store) OrderRefByPublicID(ctx context.Context, publicID string) (OrderRef, error) {
	var ref OrderRef
	var invoiceID sql.NullInt64
	err := s.db.QueryRowContext(ctx,
		`SELECT id, invoice_id, branch_id FROM orders WHERE public_id = ?`, publicID,
	).Scan(&ref.ID, &invoiceID, &ref.BranchID)
	if err != nil {
		return OrderRef{}, err
	}
	ref.InvoiceID = invoiceID.Int64
	return ref, nil
}

// PaperByPublicID resolves a catalog paper by public_id, or
// sql.ErrNoRows when unknown.
func (s *Store) PaperByPublicID(ctx context.Context, publicID string) (Paper, error) {
	var p Paper
	var price int64
	err := s.db.QueryRowContext(ctx,
		`SELECT id, public_id, kind, gsm, width_mm, height_mm, price_per_sheet, stock_sheets, unit, min_stock
		   FROM papers WHERE public_id = ?`, publicID,
	).Scan(&p.ID, &p.PublicID, &p.Kind, &p.GSM, &p.WidthMM, &p.HeightMM, &price, &p.StockSheets, &p.Unit, &p.MinStock)
	if err != nil {
		return Paper{}, err
	}
	p.PricePerSheet = money.Piaster(price)
	return p, nil
}

const uploadSelect = `SELECT id, public_id, kind, stored_name, original_name, ext, size_bytes,
	order_id, invoice_id, paper_id, branch_id, created_by, created_at FROM uploads`

type uploadScanner interface {
	Scan(dest ...any) error
}

func scanUpload(sc uploadScanner) (Upload, error) {
	var up Upload
	var orderID, invoiceID, paperID sql.NullInt64
	err := sc.Scan(&up.ID, &up.PublicID, &up.Kind, &up.StoredName, &up.OriginalName,
		&up.Ext, &up.SizeBytes, &orderID, &invoiceID, &paperID,
		&up.BranchID, &up.CreatedBy, &up.CreatedAt)
	if err != nil {
		return Upload{}, err
	}
	up.OrderID, up.InvoiceID, up.PaperID = orderID.Int64, invoiceID.Int64, paperID.Int64
	return up, nil
}

// nullID maps the zero id to SQL NULL for the nullable link columns.
func nullID(id int64) any {
	if id <= 0 {
		return nil
	}
	return id
}
