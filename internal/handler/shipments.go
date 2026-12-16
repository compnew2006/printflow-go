// Shipment/delivery tracking (Stage 10, Task F8): the management
// surface for an order's parcels.
//
//	GET  /work-orders/{publicID}/shipments                              list + add form
//	POST /work-orders/{publicID}/shipments                              add a parcel
//	POST /work-orders/{publicID}/shipments/{shipmentPublicID}/correct   auditable correction
//
// Access is management by default: shipments.view for the page,
// shipments.manage for add/correct (employee/workshop/designer hold
// neither). The permission is checked before the order lookup, so a
// user without the switch cannot probe which orders exist. CSRF on
// every POST (checkCustomerCSRF; router-wide RequireCSRF is defence
// in depth). Branch scope is the session branch unless
// branches.cross — another branch's order (or a shipment named under
// the wrong order) is a generic 404, exactly like an unknown id.
//
// HARD RULE (plan F8): adding or correcting a shipment never moves
// the job stage and never sends a message on its own. This handler
// calls no notifier and no stage transition; the store writes only
// shipments/shipment_events/activity_log. The page says so, so a
// manager marking a parcel 'delivered' knows the stage move is a
// separate, deliberate action.
package handler

import (
	"errors"
	"fmt"
	"html/template"
	"log"
	"net/http"

	"printflow-go/internal/store"
	"printflow-go/internal/templates"
)

var shipmentsTemplate = template.Must(template.New("shipments").Parse(templates.ShipmentsHTML))

type shipmentStatusOption struct {
	Value string
	Label string
}

type shipmentEventRow struct {
	CreatedAt string
	Text      string
}

type shipmentRow struct {
	MethodLabel string
	TrackingNo  string
	Status      string
	StatusLabel string
	HandedTo    string
	CreatedAt   string
	CorrectURL  string
	Events      []shipmentEventRow
}

type shipmentsPage struct {
	Error         string
	OrderPublicID string
	// OrderShortID is the display-shortened order code (polish D):
	// the full hex public id stays in the title attribute.
	OrderShortID  string
	InvoiceNumber string
	CustomerName  string
	Stage         string
	Shipments     []shipmentRow
	StatusOptions []shipmentStatusOption
	CreateURL     string
	CSRFToken     string
}

// shipmentGate resolves the tenant store, checks the shipments
// permission (before any order lookup) and the branch scope, then
// loads the order + parcels. ok=false means the error response
// (403 permission, generic 404 foreign/unknown order, 500) is
// already written.
func (s *Server) shipmentGate(w http.ResponseWriter, r *http.Request, op, permMsg string) (*store.Store, store.BranchScope, store.ShipmentOrder, []store.Shipment, bool) {
	st, sqldb, ok := s.sectionStore(w, r, "الشحن والتسليم للمطبعات بس — حساب الإدارة العامة مالوش مطبعة")
	if !ok {
		return nil, store.BranchScope{}, store.ShipmentOrder{}, nil, false
	}
	if !requirePermission(w, r, sqldb, "shipments", op, permMsg) {
		return nil, store.BranchScope{}, store.ShipmentOrder{}, nil, false
	}
	sc, ok := sessionBranchScope(w, r, sqldb)
	if !ok {
		return nil, store.BranchScope{}, store.ShipmentOrder{}, nil, false
	}
	order, shipments, err := st.ShipmentsForOrder(r.Context(), r.PathValue("publicID"), sc)
	if errors.Is(err, store.ErrShipmentNotFound) {
		http.NotFound(w, r)
		return nil, store.BranchScope{}, store.ShipmentOrder{}, nil, false
	}
	if err != nil {
		log.Printf("load shipments: %v", err)
		http.Error(w, "internal error", http.StatusInternalServerError)
		return nil, store.BranchScope{}, store.ShipmentOrder{}, nil, false
	}
	return st, sc, order, shipments, true
}

// ShipmentsPage serves GET /work-orders/{publicID}/shipments
// (shipments.view).
func (s *Server) ShipmentsPage(w http.ResponseWriter, r *http.Request) {
	s.RequireAuth(func(w http.ResponseWriter, r *http.Request) {
		_, _, order, shipments, ok := s.shipmentGate(w, r, "view", "مش مسموح لك تشوف الشحن والتسليم")
		if !ok {
			return
		}
		s.renderShipments(w, r, order, shipments, http.StatusOK, "")
	})(w, r)
}

// ShipmentCreate serves POST /work-orders/{publicID}/shipments
// (shipments.manage): one new parcel, status pending. Validation
// refusals re-render at 422 and store nothing.
func (s *Server) ShipmentCreate(w http.ResponseWriter, r *http.Request) {
	s.RequireAuth(func(w http.ResponseWriter, r *http.Request) {
		user := UserFromContext(r)
		if !s.checkCustomerCSRF(w, r) {
			return
		}
		st, sc, order, shipments, ok := s.shipmentGate(w, r, "manage", "مش مسموح لك تدير الشحن والتسليم")
		if !ok {
			return
		}
		_, err := st.AddShipment(r.Context(), store.AddShipmentInput{
			OrderPublicID: order.PublicID,
			Method:        r.FormValue("method"),
			TrackingNo:    r.FormValue("tracking_no"),
			HandedTo:      r.FormValue("handed_to"),
			Scope:         sc,
			ActorID:       user.ID,
		})
		if err != nil {
			s.shipmentMutationError(w, r, order, shipments, err, "add shipment")
			return
		}
		http.Redirect(w, r, "/work-orders/"+order.PublicID+"/shipments", http.StatusSeeOther)
	})(w, r)
}

// ShipmentCorrect serves
// POST /work-orders/{publicID}/shipments/{shipmentPublicID}/correct
// (shipments.manage): an auditable status/tracking correction. The
// old values stay in the event history on the page.
func (s *Server) ShipmentCorrect(w http.ResponseWriter, r *http.Request) {
	s.RequireAuth(func(w http.ResponseWriter, r *http.Request) {
		user := UserFromContext(r)
		if !s.checkCustomerCSRF(w, r) {
			return
		}
		st, sc, order, shipments, ok := s.shipmentGate(w, r, "manage", "مش مسموح لك تدير الشحن والتسليم")
		if !ok {
			return
		}
		err := st.CorrectShipment(r.Context(), store.CorrectShipmentInput{
			OrderPublicID:    order.PublicID,
			ShipmentPublicID: r.PathValue("shipmentPublicID"),
			Status:           r.FormValue("status"),
			TrackingNo:       r.FormValue("tracking_no"),
			Scope:            sc,
			ActorID:          user.ID,
		})
		if err != nil {
			s.shipmentMutationError(w, r, order, shipments, err, "correct shipment")
			return
		}
		http.Redirect(w, r, "/work-orders/"+order.PublicID+"/shipments", http.StatusSeeOther)
	})(w, r)
}

// shipmentMutationError maps a store refusal: foreign/unknown is the
// generic 404, validation re-renders the page at 422 with the Arabic
// reason, anything else is a logged 500.
func (s *Server) shipmentMutationError(w http.ResponseWriter, r *http.Request, order store.ShipmentOrder, shipments []store.Shipment, err error, what string) {
	switch {
	case errors.Is(err, store.ErrShipmentNotFound):
		http.NotFound(w, r)
	case errors.Is(err, store.ErrValidation):
		s.renderShipments(w, r, order, shipments, http.StatusUnprocessableEntity, err.Error())
	default:
		log.Printf("%s: %v", what, err)
		http.Error(w, "internal error", http.StatusInternalServerError)
	}
}

// shipmentEventText renders one audit event: the creation, or a
// correction with the old status/tracking kept visible.
func shipmentEventText(ev store.ShipmentEvent) string {
	if ev.OldStatus == "" {
		text := "اتعمل الطرد: " + store.ShipmentStatusLabel(ev.NewStatus)
		if ev.NewTrackingNo != "" {
			text += " — رقم التتبع " + ev.NewTrackingNo
		}
		return text
	}
	return fmt.Sprintf("تصحيح: من %s (تتبع %s) لـ %s (تتبع %s)",
		store.ShipmentStatusLabel(ev.OldStatus), trackingOrDash(ev.OldTrackingNo),
		store.ShipmentStatusLabel(ev.NewStatus), trackingOrDash(ev.NewTrackingNo))
}

func trackingOrDash(trackingNo string) string {
	if trackingNo == "" {
		return "—"
	}
	return trackingNo
}

// shortPublicID shortens a long hex public id for display
// (first 8 + ellipsis); short ids pass through unchanged.
func shortPublicID(id string) string {
	if len(id) <= 12 {
		return id
	}
	return id[:8] + "…"
}

func (s *Server) renderShipments(w http.ResponseWriter, r *http.Request, order store.ShipmentOrder, shipments []store.Shipment, status int, errMsg string) {
	token, err := s.sessionCSRFToken(r)
	if err != nil {
		http.Error(w, "internal error", http.StatusInternalServerError)
		return
	}
	page := shipmentsPage{
		Error:         errMsg,
		OrderPublicID: order.PublicID,
		OrderShortID:  shortPublicID(order.PublicID),
		InvoiceNumber: order.InvoiceNumber,
		CustomerName:  order.CustomerName,
		Stage:         order.Stage,
		CreateURL:     "/work-orders/" + order.PublicID + "/shipments",
		CSRFToken:     token,
	}
	for _, status := range store.ShipmentStatuses {
		page.StatusOptions = append(page.StatusOptions, shipmentStatusOption{
			Value: status, Label: store.ShipmentStatusLabel(status),
		})
	}
	for _, sh := range shipments {
		row := shipmentRow{
			MethodLabel: store.ShipmentMethodLabel(sh.Method),
			TrackingNo:  sh.TrackingNo,
			Status:      sh.Status,
			StatusLabel: store.ShipmentStatusLabel(sh.Status),
			HandedTo:    sh.HandedTo,
			CreatedAt:   formatInvoiceDate(sh.CreatedAt),
			CorrectURL:  "/work-orders/" + order.PublicID + "/shipments/" + sh.PublicID + "/correct",
		}
		for _, ev := range sh.Events {
			row.Events = append(row.Events, shipmentEventRow{
				CreatedAt: formatInvoiceDate(ev.CreatedAt), Text: shipmentEventText(ev),
			})
		}
		page.Shipments = append(page.Shipments, row)
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.WriteHeader(status)
	_ = shipmentsTemplate.Execute(w, page)
}
