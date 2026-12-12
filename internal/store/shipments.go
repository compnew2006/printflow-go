package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"unicode/utf8"
)

// Shipment/delivery tracking (Stage 10, Task F8).
//
// A work order may ship in several parcels; each parcel is one
// shipments row (migration 036): method pickup/delivery, a tracking
// reference (required for delivery, optional for pickup), who it was
// handed to, and a status. Corrections (status and/or tracking
// reference, any direction — fixing a mistake is the point) are
// audited in shipment_events with the old values kept, and the
// creation itself is the first event.
//
// HARD RULE (plan F8): a shipment change NEVER moves the job stage
// and NEVER sends a message on its own. Nothing in this file writes
// orders.stage_id / ready_for_delivery or a notifications row; stage
// moves stay with SetStage and its order-ready notification. A
// 'delivered' shipment on a جاهز للتسليم order leaves the order
// exactly there until a human moves the stage.
//
// Scope: every entry point takes the caller's BranchScope and names
// the order by public id; an order (or shipment) outside the scope,
// a shipment under a different order, and an unknown id are all
// ErrShipmentNotFound — indistinguishable, so existence never leaks
// across branches. The shipment inherits the order's branch.

const (
	ShipmentMethodPickup   = "pickup"
	ShipmentMethodDelivery = "delivery"

	ShipmentStatusPending    = "pending"
	ShipmentStatusHandedOver = "handed_over"
	ShipmentStatusInTransit  = "in_transit"
	ShipmentStatusDelivered  = "delivered"
	ShipmentStatusReturned   = "returned"
	ShipmentStatusCancelled  = "cancelled"
)

// ShipmentStatuses is the correction form's status list, in lifecycle
// order. Corrections may pick any of them (no transition machine).
var ShipmentStatuses = []string{
	ShipmentStatusPending, ShipmentStatusHandedOver, ShipmentStatusInTransit,
	ShipmentStatusDelivered, ShipmentStatusReturned, ShipmentStatusCancelled,
}

func validShipmentStatus(status string) bool {
	for _, s := range ShipmentStatuses {
		if s == status {
			return true
		}
	}
	return false
}

// ErrShipmentNotFound covers unknown order, unknown shipment, a
// shipment under another order, and anything outside the caller's
// branch scope — all the same, so the handler's 404 leaks nothing.
var ErrShipmentNotFound = errors.New("الشحنة غير موجودة")

// ShipmentEvent is one audited shipment change (creation included:
// old values empty). Old status/tracking are kept forever.
type ShipmentEvent struct {
	ID            int64
	PublicID      string
	ShipmentID    int64
	OldStatus     string
	NewStatus     string
	OldTrackingNo string
	NewTrackingNo string
	ChangedBy     int64
	CreatedAt     string
}

// Shipment is one parcel on a work order, with its audit events
// (oldest first) when loaded via ShipmentsForOrder.
type Shipment struct {
	ID         int64
	PublicID   string
	OrderID    int64
	BranchID   int64
	Method     string
	TrackingNo string
	Status     string
	HandedTo   string
	CreatedBy  int64
	CreatedAt  string
	Events     []ShipmentEvent
}

// ShipmentOrder is the order header the shipments page renders:
// stage display name + invoice/customer for context. No prices.
type ShipmentOrder struct {
	ID            int64
	PublicID      string
	StageID       int64
	Stage         string
	InvoiceNumber string
	CustomerName  string
	BranchID      int64
}

// AddShipmentInput is a new parcel on the named order, under the
// caller's branch scope. ActorID 0 (seed/test) skips the activity
// row, like the other creates; handlers always pass the session user.
type AddShipmentInput struct {
	OrderPublicID string
	Method        string
	TrackingNo    string
	HandedTo      string
	Scope         BranchScope
	ActorID       int64
}

// CorrectShipmentInput is an auditable correction of one shipment's
// status and/or tracking reference, bound to its order and the
// caller's branch scope.
type CorrectShipmentInput struct {
	OrderPublicID    string
	ShipmentPublicID string
	Status           string
	TrackingNo       string
	Scope            BranchScope
	ActorID          int64
}

const (
	shipmentTrackingMaxRunes = 120
	shipmentHandedToMaxRunes = 120
)

// validateShipmentFields trims and checks method/tracking/handed-to,
// returning the cleaned values. Delivery needs a tracking reference
// (that is what proves the handover); pickup may carry none.
func validateShipmentFields(method, trackingNo, handedTo string) (string, string, string, error) {
	method = strings.TrimSpace(method)
	trackingNo = strings.TrimSpace(trackingNo)
	handedTo = strings.TrimSpace(handedTo)
	if method != ShipmentMethodPickup && method != ShipmentMethodDelivery {
		return "", "", "", validationErrorf("طريقة التسليم لازم تكون استلام من المطبعة أو توصيل")
	}
	if method == ShipmentMethodDelivery && trackingNo == "" {
		return "", "", "", validationErrorf("رقم التتبع لازم للتوصيل")
	}
	if utf8.RuneCountInString(trackingNo) > shipmentTrackingMaxRunes {
		return "", "", "", validationErrorf("رقم التتبع طويل زيادة عن اللزوم")
	}
	if utf8.RuneCountInString(handedTo) > shipmentHandedToMaxRunes {
		return "", "", "", validationErrorf("اسم المستلم طويل زيادة عن اللزوم")
	}
	return method, trackingNo, handedTo, nil
}

// shipmentOrderTx resolves the order header under sc inside tx.
// Foreign/unknown is ErrShipmentNotFound.
func shipmentOrderTx(ctx context.Context, tx *sql.Tx, orderPublicID string, sc BranchScope) (ShipmentOrder, error) {
	query := `SELECT o.id, o.public_id, o.stage_id, st.name,
	                 COALESCE(i.number, ''), COALESCE(c.name, ''), o.branch_id
	            FROM orders o
	            JOIN stages st ON st.id = o.stage_id
	            LEFT JOIN invoices i ON i.id = o.invoice_id
	            LEFT JOIN customers c ON c.id = i.customer_id
	           WHERE o.public_id = ?`
	args := []any{orderPublicID}
	if clause, cargs := BranchScopeClause(sc); clause != "" {
		query += " AND o." + clause
		args = append(args, cargs...)
	}
	var order ShipmentOrder
	err := tx.QueryRowContext(ctx, query, args...).Scan(
		&order.ID, &order.PublicID, &order.StageID, &order.Stage,
		&order.InvoiceNumber, &order.CustomerName, &order.BranchID)
	if errors.Is(err, sql.ErrNoRows) {
		return ShipmentOrder{}, ErrShipmentNotFound
	}
	if err != nil {
		return ShipmentOrder{}, fmt.Errorf("load shipment order: %w", err)
	}
	return order, nil
}

// insertShipmentEventTx appends one audit event inside tx.
func insertShipmentEventTx(ctx context.Context, tx *sql.Tx, shipmentID int64, oldStatus, newStatus, oldTracking, newTracking string, changedBy int64) error {
	publicID, err := newPublicID()
	if err != nil {
		return fmt.Errorf("generate shipment event public id: %w", err)
	}
	if _, err := tx.ExecContext(ctx,
		`INSERT INTO shipment_events
		   (public_id, shipment_id, old_status, new_status, old_tracking_no, new_tracking_no, changed_by)
		 VALUES (?, ?, ?, ?, ?, ?, ?)`,
		publicID, shipmentID, oldStatus, newStatus, oldTracking, newTracking, changedBy); err != nil {
		return fmt.Errorf("insert shipment event: %w", err)
	}
	return nil
}

// AddShipment adds one parcel (status pending) to the named order in
// one transaction: the shipment row, its creation event, and the
// activity row commit together. The order's stage is not read for
// writing and never changes; no message is sent.
func (s *Store) AddShipment(ctx context.Context, in AddShipmentInput) (Shipment, error) {
	method, trackingNo, handedTo, err := validateShipmentFields(in.Method, in.TrackingNo, in.HandedTo)
	if err != nil {
		return Shipment{}, err
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return Shipment{}, fmt.Errorf("begin add shipment: %w", err)
	}
	defer tx.Rollback()

	order, err := shipmentOrderTx(ctx, tx, in.OrderPublicID, in.Scope)
	if err != nil {
		return Shipment{}, err
	}
	publicID, err := newPublicID()
	if err != nil {
		return Shipment{}, fmt.Errorf("generate shipment public id: %w", err)
	}
	res, err := tx.ExecContext(ctx,
		`INSERT INTO shipments
		   (public_id, order_id, branch_id, method, tracking_no, status, handed_to, created_by)
		 VALUES (?, ?, ?, ?, ?, ?, ?, ?)`,
		publicID, order.ID, order.BranchID, method, trackingNo,
		ShipmentStatusPending, handedTo, in.ActorID)
	if err != nil {
		return Shipment{}, fmt.Errorf("insert shipment: %w", err)
	}
	id, err := res.LastInsertId()
	if err != nil {
		return Shipment{}, fmt.Errorf("shipment row id: %w", err)
	}
	if err := insertShipmentEventTx(ctx, tx, id, "", ShipmentStatusPending, "", trackingNo, in.ActorID); err != nil {
		return Shipment{}, err
	}
	if err := s.logCreateTx(ctx, tx, in.ActorID, "shipment.create", "shipment", publicID, order.BranchID); err != nil {
		return Shipment{}, err
	}
	if err := tx.Commit(); err != nil {
		return Shipment{}, fmt.Errorf("commit add shipment: %w", err)
	}
	return Shipment{
		ID: id, PublicID: publicID, OrderID: order.ID, BranchID: order.BranchID,
		Method: method, TrackingNo: trackingNo, Status: ShipmentStatusPending,
		HandedTo: handedTo, CreatedBy: in.ActorID,
	}, nil
}

// ShipmentsForOrder loads the order header and its parcels (newest
// parcel last, each with its audit events oldest first) under sc.
// A foreign/unknown order is ErrShipmentNotFound.
func (s *Store) ShipmentsForOrder(ctx context.Context, orderPublicID string, sc BranchScope) (ShipmentOrder, []Shipment, error) {
	tx, err := s.db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return ShipmentOrder{}, nil, fmt.Errorf("begin list shipments: %w", err)
	}
	defer tx.Rollback()

	order, err := shipmentOrderTx(ctx, tx, orderPublicID, sc)
	if err != nil {
		return ShipmentOrder{}, nil, err
	}
	rows, err := tx.QueryContext(ctx,
		`SELECT id, public_id, order_id, branch_id, method, tracking_no,
		        status, handed_to, created_by, created_at
		   FROM shipments WHERE order_id = ? ORDER BY id`, order.ID)
	if err != nil {
		return ShipmentOrder{}, nil, fmt.Errorf("list shipments: %w", err)
	}
	defer rows.Close()
	var shipments []Shipment
	for rows.Next() {
		var sh Shipment
		if err := rows.Scan(&sh.ID, &sh.PublicID, &sh.OrderID, &sh.BranchID,
			&sh.Method, &sh.TrackingNo, &sh.Status, &sh.HandedTo,
			&sh.CreatedBy, &sh.CreatedAt); err != nil {
			return ShipmentOrder{}, nil, fmt.Errorf("scan shipment: %w", err)
		}
		shipments = append(shipments, sh)
	}
	if err := rows.Err(); err != nil {
		return ShipmentOrder{}, nil, fmt.Errorf("list shipments: %w", err)
	}
	rows.Close()

	for i := range shipments {
		events, err := shipmentEventsTx(ctx, tx, shipments[i].ID)
		if err != nil {
			return ShipmentOrder{}, nil, err
		}
		shipments[i].Events = events
	}
	return order, shipments, nil
}

func shipmentEventsTx(ctx context.Context, tx *sql.Tx, shipmentID int64) ([]ShipmentEvent, error) {
	rows, err := tx.QueryContext(ctx,
		`SELECT id, public_id, shipment_id, old_status, new_status,
		        old_tracking_no, new_tracking_no, changed_by, created_at
		   FROM shipment_events WHERE shipment_id = ? ORDER BY id`, shipmentID)
	if err != nil {
		return nil, fmt.Errorf("list shipment events: %w", err)
	}
	defer rows.Close()
	var events []ShipmentEvent
	for rows.Next() {
		var ev ShipmentEvent
		if err := rows.Scan(&ev.ID, &ev.PublicID, &ev.ShipmentID, &ev.OldStatus,
			&ev.NewStatus, &ev.OldTrackingNo, &ev.NewTrackingNo,
			&ev.ChangedBy, &ev.CreatedAt); err != nil {
			return nil, fmt.Errorf("scan shipment event: %w", err)
		}
		events = append(events, ev)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("list shipment events: %w", err)
	}
	return events, nil
}

// CorrectShipment applies an auditable correction to one shipment's
// status and/or tracking reference, in one transaction with its
// shipment_events row (old values kept) and activity row. The
// shipment must belong to the named order under the caller's scope,
// else ErrShipmentNotFound. A delivery parcel's tracking reference
// cannot be blanked, an unknown status is refused, and a correction
// that changes nothing is refused — each storing nothing. The job
// stage never moves and no message is sent (see the file rule).
func (s *Store) CorrectShipment(ctx context.Context, in CorrectShipmentInput) error {
	status := strings.TrimSpace(in.Status)
	trackingNo := strings.TrimSpace(in.TrackingNo)
	if !validShipmentStatus(status) {
		return validationErrorf("حالة الشحنة مش معروفة")
	}
	if utf8.RuneCountInString(trackingNo) > shipmentTrackingMaxRunes {
		return validationErrorf("رقم التتبع طويل زيادة عن اللزوم")
	}

	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("begin correct shipment: %w", err)
	}
	defer tx.Rollback()

	order, err := shipmentOrderTx(ctx, tx, in.OrderPublicID, in.Scope)
	if err != nil {
		return err
	}
	var sh Shipment
	err = tx.QueryRowContext(ctx,
		`SELECT id, public_id, order_id, branch_id, method, tracking_no, status
		   FROM shipments WHERE public_id = ? AND order_id = ?`,
		in.ShipmentPublicID, order.ID,
	).Scan(&sh.ID, &sh.PublicID, &sh.OrderID, &sh.BranchID, &sh.Method, &sh.TrackingNo, &sh.Status)
	if errors.Is(err, sql.ErrNoRows) {
		return ErrShipmentNotFound
	}
	if err != nil {
		return fmt.Errorf("load shipment for correction: %w", err)
	}
	if sh.Method == ShipmentMethodDelivery && trackingNo == "" {
		return validationErrorf("رقم التتبع لازم للتوصيل")
	}
	if status == sh.Status && trackingNo == sh.TrackingNo {
		return validationErrorf("مفيش تغيير — الحالة ورقم التتبع زي ما هما")
	}
	if _, err := tx.ExecContext(ctx,
		`UPDATE shipments SET status = ?, tracking_no = ? WHERE id = ?`,
		status, trackingNo, sh.ID); err != nil {
		return fmt.Errorf("correct shipment: %w", err)
	}
	if err := insertShipmentEventTx(ctx, tx, sh.ID, sh.Status, status, sh.TrackingNo, trackingNo, in.ActorID); err != nil {
		return err
	}
	if err := s.logCreateTx(ctx, tx, in.ActorID, "shipment.correct", "shipment", sh.PublicID, order.BranchID); err != nil {
		return err
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("commit correct shipment: %w", err)
	}
	return nil
}

// PortalShipment is one parcel as the customer sees it: invoice
// number, method, tracking reference and status. No handed-to (an
// internal/courier name), no prices, no branch internals.
type PortalShipment struct {
	InvoiceNumber string
	Method        string
	TrackingNo    string
	Status        string
	CreatedAt     string
}

// PortalShipments loads the customer's own parcels under the token's
// branch scope, newest first. The customer filter goes through the
// order's invoice — a shipment on an order with no invoice, or
// another customer's invoice, can never render here.
func (s *Store) PortalShipments(ctx context.Context, customerID, branchID int64) ([]PortalShipment, error) {
	clause, args := portalBranchClause("sh", branchID)
	rows, err := s.db.QueryContext(ctx,
		`SELECT COALESCE(i.number, ''), sh.method, sh.tracking_no, sh.status, sh.created_at
		   FROM shipments sh
		   JOIN orders o ON o.id = sh.order_id
		   JOIN invoices i ON i.id = o.invoice_id
		  WHERE i.customer_id = ?`+clause+`
		  ORDER BY sh.id DESC`,
		append([]any{customerID}, args...)...,
	)
	if err != nil {
		return nil, fmt.Errorf("portal shipments: %w", err)
	}
	defer rows.Close()
	var shipments []PortalShipment
	for rows.Next() {
		var sh PortalShipment
		if err := rows.Scan(&sh.InvoiceNumber, &sh.Method, &sh.TrackingNo,
			&sh.Status, &sh.CreatedAt); err != nil {
			return nil, fmt.Errorf("scan portal shipment: %w", err)
		}
		shipments = append(shipments, sh)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("portal shipments: %w", err)
	}
	return shipments, nil
}

// ShipmentMethodLabel renders a stored method in Arabic.
func ShipmentMethodLabel(method string) string {
	switch method {
	case ShipmentMethodPickup:
		return "استلام من المطبعة"
	case ShipmentMethodDelivery:
		return "توصيل"
	default:
		return method
	}
}

// ShipmentStatusLabel renders a stored status in Arabic (” for the
// creation event's empty old status is the caller's concern).
func ShipmentStatusLabel(status string) string {
	switch status {
	case ShipmentStatusPending:
		return "قيد التجهيز"
	case ShipmentStatusHandedOver:
		return "تم التسليم للمندوب"
	case ShipmentStatusInTransit:
		return "في الطريق"
	case ShipmentStatusDelivered:
		return "تم التسليم"
	case ShipmentStatusReturned:
		return "مرتجع"
	case ShipmentStatusCancelled:
		return "ملغي"
	default:
		return status
	}
}
