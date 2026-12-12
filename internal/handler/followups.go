// Customer notifications + follow-ups page (Stage 10, Task F3).
//
// Notifications: entering جاهز للتسليم and finalising (issuing) an
// invoice send the customer a WhatsApp message through the owner's
// existing Gowa gateway (internal/notify; env-configured, disabled
// when unset). The send happens AFTER the transition/finalise has
// committed and its failure is only logged + recorded in the
// notifications table — it never blocks or rolls back the work.
//
// Follow-ups: GET /follow-ups is the management chase list (quiet
// quotes + unchased overdue invoices, value-ranked, branch-scoped,
// followups.view). POST /follow-ups/chase sends the reminder for
// one listed row; a successful send is recorded and the row leaves
// the list, a disabled notifier refuses (422) instead of pretending
// the chase happened.
package handler

import (
	"context"
	"database/sql"
	"errors"
	"html/template"
	"log"
	"net/http"
	"strings"
	"time"

	"printflow-go/internal/notify"
	"printflow-go/internal/store"
	"printflow-go/internal/templates"
)

var followUpsTemplate = template.Must(template.New("followups").Parse(templates.FollowUpsHTML))

// notifyTimeout bounds one gateway send so a hung gateway cannot
// stall the request that triggered it.
const notifyTimeout = 5 * time.Second

// notifier returns the configured notifier, or the disabled no-op
// when none was wired (struct-literal Server, tests that do not
// care, production without gateway env).
func (s *Server) notifier() notify.Notifier {
	if s.Notifier == nil {
		return notify.DisabledNotifier{}
	}
	return s.Notifier
}

// sendNotification delivers one templated message and records the
// attempt. It returns the send error for callers that must surface
// it (the manual chase); automatic notifications ignore it beyond
// the log. Disabled notifier or missing/invalid phone: nothing is
// sent and nothing is recorded as sent.
func (s *Server) sendNotification(ctx context.Context, st *store.Store, templateCode, entity, entityPublicID string, contact store.CustomerContact, params map[string]string, byUser int64) error {
	n := s.notifier()
	if !notify.Enabled(n) {
		return nil
	}
	phone, err := notify.NormalizePhone(contact.CustomerPhone)
	if err != nil {
		log.Printf("notify %s %s: skip, %v", templateCode, entityPublicID, err)
		return err
	}
	sendCtx, cancel := context.WithTimeout(ctx, notifyTimeout)
	defer cancel()
	sendErr := n.Send(sendCtx, phone, templateCode, params)
	rec := store.NotificationRecord{
		Template: templateCode, Entity: entity, EntityPublicID: entityPublicID,
		Recipient: phone, Status: store.NotificationSent,
		BranchID: contact.BranchID, CreatedBy: byUser,
	}
	if sendErr != nil {
		rec.Status = store.NotificationFailed
		rec.Error = sendErr.Error()
		log.Printf("notify %s %s to %s failed: %v", templateCode, entityPublicID, phone, sendErr)
	}
	if err := st.RecordNotification(ctx, rec); err != nil {
		log.Printf("notify %s %s: record attempt: %v", templateCode, entityPublicID, err)
	}
	return sendErr
}

// notifyOrderReady sends the جاهز للتسليم message for an order that
// just entered that stage. Best-effort: every failure is logged,
// nothing propagates to the transition response.
func (s *Server) notifyOrderReady(ctx context.Context, st *store.Store, orderPublicID string, byUser int64) {
	if !notify.Enabled(s.notifier()) {
		return
	}
	contact, err := st.OrderCustomerContact(ctx, orderPublicID)
	if err != nil {
		log.Printf("notify order_ready %s: contact: %v", orderPublicID, err)
		return
	}
	_ = s.sendNotification(ctx, st, notify.TemplateOrderReady, "order", orderPublicID, contact,
		map[string]string{
			"customer_name":  contact.CustomerName,
			"invoice_number": contact.InvoiceNumber,
		}, byUser)
}

// notifyInvoiceIssued sends the invoice-issued message after a
// finalise commits. Best-effort, like notifyOrderReady.
func (s *Server) notifyInvoiceIssued(ctx context.Context, st *store.Store, inv store.Invoice, byUser int64) {
	if !notify.Enabled(s.notifier()) {
		return
	}
	contact, err := st.InvoiceCustomerContact(ctx, inv.PublicID)
	if err != nil {
		log.Printf("notify invoice_issued %s: contact: %v", inv.PublicID, err)
		return
	}
	_, _, grand, err := st.InvoiceTotals(ctx, inv.ID)
	if err != nil {
		log.Printf("notify invoice_issued %s: totals: %v", inv.PublicID, err)
		return
	}
	_ = s.sendNotification(ctx, st, notify.TemplateInvoiceIssued, "invoice", inv.PublicID, contact,
		map[string]string{
			"customer_name":  contact.CustomerName,
			"invoice_number": inv.Number,
			"total":          grand.String(),
		}, byUser)
}

type followUpRow struct {
	Kind         string
	KindLabel    string
	PublicID     string
	Number       string
	CustomerName string
	Phone        string
	Value        string
	AgeDays      int
}

type followUpsPage struct {
	Error   string
	Enabled bool
	Rows    []followUpRow
	// Aging buckets (Task F4): remaining balances of finalised
	// invoices by age since finalising, same branch scope as Rows.
	AgingCurrent string
	Aging30      string
	Aging60      string
	Aging90Plus  string
	AgingTotal   string
	// CSRFToken renders the chase forms.
	CSRFToken string
}

// followUpsStore resolves the tenant store like the other
// management pages (403 Arabic for a system session).
func (s *Server) followUpsStore(w http.ResponseWriter, r *http.Request) (*store.Store, *sql.DB, bool) {
	st, sqldb, err := s.workOrderStore(r)
	if errors.Is(err, errSystemSession) {
		http.Error(w, "المتابعات للمطبعات بس — حساب الإدارة العامة مالوش مطبعة", http.StatusForbidden)
		return nil, nil, false
	}
	if err != nil {
		log.Printf("follow-ups store: %v", err)
		http.Error(w, "internal error", http.StatusInternalServerError)
		return nil, nil, false
	}
	return st, sqldb, true
}

// FollowUpsPage serves GET /follow-ups (followups.view — management
// by default; workshop/designer/employee get 403, the list carries
// prices and customer phones).
func (s *Server) FollowUpsPage(w http.ResponseWriter, r *http.Request) {
	s.RequireAuth(func(w http.ResponseWriter, r *http.Request) {
		st, sqldb, ok := s.followUpsStore(w, r)
		if !ok {
			return
		}
		if !requirePermission(w, r, sqldb, "followups", "view", "مش مسموح لك تشوف المتابعات") {
			return
		}
		sc, ok := sessionBranchScope(w, r, sqldb)
		if !ok {
			return
		}
		s.renderFollowUps(w, r, st, sc, http.StatusOK, "")
	})(w, r)
}

func (s *Server) renderFollowUps(w http.ResponseWriter, r *http.Request, st *store.Store, sc store.BranchScope, status int, errMsg string) {
	rows, err := st.FollowUps(r.Context(), sc, time.Now())
	if err != nil {
		log.Printf("follow-ups list: %v", err)
		http.Error(w, "internal error", http.StatusInternalServerError)
		return
	}
	token, err := s.sessionCSRFToken(r)
	if err != nil {
		http.Error(w, "internal error", http.StatusInternalServerError)
		return
	}
	current, d30, d60, d90plus, err := st.AgingBuckets(r.Context(), sc, time.Now())
	if err != nil {
		log.Printf("aging buckets: %v", err)
		http.Error(w, "internal error", http.StatusInternalServerError)
		return
	}
	page := followUpsPage{
		Error: errMsg, Enabled: notify.Enabled(s.notifier()), CSRFToken: token,
		AgingCurrent: current.String(), Aging30: d30.String(),
		Aging60: d60.String(), Aging90Plus: d90plus.String(),
		AgingTotal: (current + d30 + d60 + d90plus).String(),
	}
	for _, row := range rows {
		label := "عرض سعر هادي"
		if row.Kind == store.FollowUpInvoice {
			label = "فاتورة مستحقة"
		}
		page.Rows = append(page.Rows, followUpRow{
			Kind: row.Kind, KindLabel: label, PublicID: row.PublicID,
			Number: row.Number, CustomerName: row.CustomerName,
			Phone: row.CustomerPhone, Value: row.Value.String(), AgeDays: row.AgeDays,
		})
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.WriteHeader(status)
	_ = followUpsTemplate.Execute(w, page)
}

// FollowUpChase serves POST /follow-ups/chase (kind + public_id):
// send the reminder for one row of the current chase list. The row
// must still be on the list inside the caller's branch scope — an
// unknown, other-branch, or already-chased target is 404 and sends
// nothing, so the endpoint cannot be used to spam arbitrary
// customers. Disabled notifier or missing phone is 422 and records
// nothing as sent; a gateway failure is 502 with the failed attempt
// recorded (the row stays on the list).
func (s *Server) FollowUpChase(w http.ResponseWriter, r *http.Request) {
	s.RequireAuth(func(w http.ResponseWriter, r *http.Request) {
		user := UserFromContext(r)
		if !s.checkCustomerCSRF(w, r) {
			return
		}
		st, sqldb, ok := s.followUpsStore(w, r)
		if !ok {
			return
		}
		if !requirePermission(w, r, sqldb, "followups", "view", "مش مسموح لك تبعت متابعات") {
			return
		}
		sc, ok := sessionBranchScope(w, r, sqldb)
		if !ok {
			return
		}
		kind := strings.TrimSpace(r.FormValue("kind"))
		publicID := strings.TrimSpace(r.FormValue("public_id"))
		rows, err := st.FollowUps(r.Context(), sc, time.Now())
		if err != nil {
			log.Printf("follow-ups chase list: %v", err)
			http.Error(w, "internal error", http.StatusInternalServerError)
			return
		}
		var target *store.FollowUp
		for i := range rows {
			if rows[i].Kind == kind && rows[i].PublicID == publicID {
				target = &rows[i]
				break
			}
		}
		if target == nil {
			http.Error(w, "المتابعة دي مش موجودة في القايمة", http.StatusNotFound)
			return
		}
		if !notify.Enabled(s.notifier()) {
			s.renderFollowUps(w, r, st, sc, http.StatusUnprocessableEntity,
				"إشعارات الواتساب مش مفعّلة — ظبط بوابة الواتساب الأول عشان التذكير يتبعت فعلًا")
			return
		}
		if _, err := notify.NormalizePhone(target.CustomerPhone); err != nil {
			s.renderFollowUps(w, r, st, sc, http.StatusUnprocessableEntity,
				"رقم تليفون العميل مش صالح للإرسال — صحّح رقمه الأول")
			return
		}
		templateCode := notify.TemplateQuoteFollowUp
		params := map[string]string{
			"customer_name": target.CustomerName,
			"quote_number":  target.Number,
			"total":         target.Value.String(),
		}
		if target.Kind == store.FollowUpInvoice {
			templateCode = notify.TemplateInvoiceReminder
			params = map[string]string{
				"customer_name":  target.CustomerName,
				"invoice_number": target.Number,
				"total":          target.Value.String(),
			}
		}
		contact := store.CustomerContact{
			CustomerName: target.CustomerName, CustomerPhone: target.CustomerPhone,
			BranchID: target.BranchID,
		}
		if err := s.sendNotification(r.Context(), st, templateCode, target.Kind, target.PublicID, contact, params, user.ID); err != nil {
			s.renderFollowUps(w, r, st, sc, http.StatusBadGateway,
				"التذكير ما اتبعتش — بوابة الواتساب ردت بخطأ، جرّب تاني")
			return
		}
		http.Redirect(w, r, "/follow-ups", http.StatusSeeOther)
	})(w, r)
}
