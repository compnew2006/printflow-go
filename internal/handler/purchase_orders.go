// Purchase orders (Stage 10, Task F5): the management surface for
// supplier orders with partial receiving.
//
//	GET  /purchase-orders                 list (branch-scoped) + create form
//	POST /purchase-orders                 create (supplier + paper lines)
//	GET  /purchase-orders/{publicID}      detail + per-line receive forms
//	POST /purchase-orders/{publicID}/receive  record a partial receipt
//
// Access is management by default: purchase_orders.view/create/receive
// (employee/workshop/designer hold none of them). CSRF on every POST
// (checkCustomerCSRF; router-wide RequireCSRF is defence in depth).
// Branch scope is the session branch unless branches.cross — a PO of
// another branch is a generic 404 on view and receive, and never
// appears in the list. A new PO is created for the session branch, so
// received stock lands in that branch's branch_stock. Prices are EGP
// text parsed to int64 piasters server-side (parseMoneyEGP, never a
// float); the store refuses over-receiving, unknown supplier/paper and
// invalid lines — each refusal re-renders at 422 with the Arabic
// reason and stores nothing.
package handler

import (
	"errors"
	"fmt"
	"html/template"
	"log"
	"net/http"
	"strconv"
	"strings"

	"printflow-go/internal/store"
	"printflow-go/internal/templates"
)

var (
	purchaseOrdersTemplate = template.Must(template.New("purchase_orders").Parse(templates.PurchaseOrdersHTML))
	purchaseOrderTemplate  = template.Must(template.New("purchase_order").Parse(templates.PurchaseOrderHTML))
)

// poLineSlots is how many (optional) line rows the create form shows.
// Blank rows are ignored; at least one filled row is required.
const poLineSlots = 5

// poStatusLabel renders a stored PO status in Arabic.
func poStatusLabel(status string) string {
	switch status {
	case store.POStatusOrdered:
		return "مطلوب"
	case store.POStatusPartial:
		return "استلام جزئي"
	case store.POStatusReceived:
		return "تم الاستلام"
	default:
		return status
	}
}

type poRow struct {
	SupplierName    string
	ConfirmationRef string
	StatusLabel     string
	Total           string
	CreatedAt       string
	URL             string
}

type poSupplierOption struct {
	PublicID string
	Name     string
}

type poPaperOption struct {
	PublicID string
	Label    string
}

type purchaseOrdersPage struct {
	Error               string
	Orders              []poRow
	Suppliers           []poSupplierOption
	Papers              []poPaperOption
	LineSlots           []int
	CSRFToken           string
	FormConfirmationRef string
}

type poLineRow struct {
	PublicID     string
	PaperLabel   string
	QtyOrdered   int
	QtyReceived  int
	QtyRemaining int
	UnitPrice    string
	LineTotal    string
	CanReceive   bool
}

type purchaseOrderPage struct {
	Error           string
	SupplierName    string
	ConfirmationRef string
	StatusLabel     string
	Total           string
	CreatedAt       string
	Lines           []poLineRow
	ReceiveURL      string
	CSRFToken       string
}

// PurchaseOrdersList serves GET /purchase-orders (purchase_orders.view).
func (s *Server) PurchaseOrdersList(w http.ResponseWriter, r *http.Request) {
	s.RequireAuth(func(w http.ResponseWriter, r *http.Request) {
		st, sqldb, ok := s.sectionStore(w, r, "أوامر الشراء للمطبعات بس — حساب الإدارة العامة مالوش مطبعة")
		if !ok {
			return
		}
		if !requirePermission(w, r, sqldb, "purchase_orders", "view", "مش مسموح لك تشوف أوامر الشراء") {
			return
		}
		sc, ok := sessionBranchScope(w, r, sqldb)
		if !ok {
			return
		}
		s.renderPurchaseOrders(w, r, st, sc, http.StatusOK, "", "")
	})(w, r)
}

// PurchaseOrderCreate serves POST /purchase-orders
// (purchase_orders.create). Supplier and papers are named by public
// id only; the PO belongs to the session branch.
func (s *Server) PurchaseOrderCreate(w http.ResponseWriter, r *http.Request) {
	s.RequireAuth(func(w http.ResponseWriter, r *http.Request) {
		user := UserFromContext(r)
		if !s.checkCustomerCSRF(w, r) {
			return
		}
		st, sqldb, ok := s.sectionStore(w, r, "أوامر الشراء للمطبعات بس — حساب الإدارة العامة مالوش مطبعة")
		if !ok {
			return
		}
		if !requirePermission(w, r, sqldb, "purchase_orders", "create", "مش مسموح لك تعمل أوامر شراء") {
			return
		}
		sc, ok := sessionBranchScope(w, r, sqldb)
		if !ok {
			return
		}
		confirmationRef := strings.TrimSpace(r.FormValue("confirmation_ref"))
		fail := func(msg string) {
			s.renderPurchaseOrders(w, r, st, sc, http.StatusUnprocessableEntity, msg, confirmationRef)
		}

		supplier, err := st.SupplierByPublicID(r.Context(), strings.TrimSpace(r.FormValue("supplier")))
		if errors.Is(err, store.ErrSupplierNotFound) {
			fail("اختار المورد")
			return
		}
		if err != nil {
			log.Printf("purchase order supplier lookup: %v", err)
			http.Error(w, "internal error", http.StatusInternalServerError)
			return
		}

		papers := r.Form["paper"]
		qtys := r.Form["qty"]
		prices := r.Form["price"]
		var lines []store.PurchaseOrderLineInput
		for i, paperPublicID := range papers {
			paperPublicID = strings.TrimSpace(paperPublicID)
			if paperPublicID == "" {
				continue // blank line slot
			}
			qtyRaw, priceRaw := "", ""
			if i < len(qtys) {
				qtyRaw = strings.TrimSpace(qtys[i])
			}
			if i < len(prices) {
				priceRaw = strings.TrimSpace(prices[i])
			}
			qty, err := strconv.Atoi(qtyRaw)
			if err != nil || qty <= 0 {
				fail("كمية كل بند لازم تكون رقم أكبر من صفر")
				return
			}
			price, parsed := parseMoneyEGP(priceRaw)
			if !parsed {
				fail("سعر الورقة مش صالح — اكتبه بالجنيه زي 8 أو 8.50")
				return
			}
			paper, err := st.PaperByPublicID(r.Context(), paperPublicID)
			if err != nil {
				fail("الورق المختار مش موجود في الكتالوج")
				return
			}
			lines = append(lines, store.PurchaseOrderLineInput{
				PaperID: paper.ID, QtyOrdered: qty, UnitPrice: price,
			})
		}
		if len(lines) == 0 {
			fail("أمر الشراء لازم يكون فيه بند واحد على الأقل")
			return
		}

		po, err := st.CreatePurchaseOrder(r.Context(), store.CreatePurchaseOrderInput{
			SupplierID:      supplier.ID,
			BranchID:        sessionBranchID(user),
			ConfirmationRef: confirmationRef,
			CreatedBy:       user.ID,
			Lines:           lines,
		})
		if err != nil {
			if errors.Is(err, store.ErrValidation) {
				fail(err.Error())
				return
			}
			log.Printf("create purchase order: %v", err)
			http.Error(w, "internal error", http.StatusInternalServerError)
			return
		}
		// Post/Redirect/Get: a reload never re-creates the PO.
		http.Redirect(w, r, "/purchase-orders/"+po.PublicID, http.StatusSeeOther)
	})(w, r)
}

// loadScopedPO resolves the {publicID} path value under the session
// branch scope, writing the error response itself (generic 404 for
// unknown or foreign-branch, 403 permission, 500 otherwise).
func (s *Server) loadScopedPO(w http.ResponseWriter, r *http.Request, op, permMsg string) (*store.Store, store.PurchaseOrder, bool) {
	st, sqldb, ok := s.sectionStore(w, r, "أوامر الشراء للمطبعات بس — حساب الإدارة العامة مالوش مطبعة")
	if !ok {
		return nil, store.PurchaseOrder{}, false
	}
	if !requirePermission(w, r, sqldb, "purchase_orders", op, permMsg) {
		return nil, store.PurchaseOrder{}, false
	}
	sc, ok := sessionBranchScope(w, r, sqldb)
	if !ok {
		return nil, store.PurchaseOrder{}, false
	}
	po, err := st.PurchaseOrderByPublicID(r.Context(), r.PathValue("publicID"), sc)
	if errors.Is(err, store.ErrPurchaseOrderNotFound) {
		http.NotFound(w, r)
		return nil, store.PurchaseOrder{}, false
	}
	if err != nil {
		log.Printf("load purchase order: %v", err)
		http.Error(w, "internal error", http.StatusInternalServerError)
		return nil, store.PurchaseOrder{}, false
	}
	return st, po, true
}

// PurchaseOrderView serves GET /purchase-orders/{publicID}
// (purchase_orders.view).
func (s *Server) PurchaseOrderView(w http.ResponseWriter, r *http.Request) {
	s.RequireAuth(func(w http.ResponseWriter, r *http.Request) {
		_, po, ok := s.loadScopedPO(w, r, "view", "مش مسموح لك تشوف أوامر الشراء")
		if !ok {
			return
		}
		s.renderPurchaseOrder(w, r, po, http.StatusOK, "")
	})(w, r)
}

// PurchaseOrderReceive serves POST /purchase-orders/{publicID}/receive
// (purchase_orders.receive): one partial receipt against one line,
// named by its public id. Over-receiving re-renders at 422 and stores
// nothing.
func (s *Server) PurchaseOrderReceive(w http.ResponseWriter, r *http.Request) {
	s.RequireAuth(func(w http.ResponseWriter, r *http.Request) {
		if !s.checkCustomerCSRF(w, r) {
			return
		}
		st, po, ok := s.loadScopedPO(w, r, "receive", "مش مسموح لك تستلم أوامر شراء")
		if !ok {
			return
		}
		linePublicID := strings.TrimSpace(r.FormValue("line"))
		var lineID int64
		for _, line := range po.Lines {
			if line.PublicID == linePublicID {
				lineID = line.ID
				break
			}
		}
		if lineID == 0 {
			http.NotFound(w, r)
			return
		}
		qty, err := strconv.Atoi(strings.TrimSpace(r.FormValue("qty")))
		if err != nil || qty <= 0 {
			s.renderPurchaseOrder(w, r, po, http.StatusUnprocessableEntity,
				"كمية الاستلام لازم تكون رقم أكبر من صفر")
			return
		}
		if err := st.ReceivePO(r.Context(), po.ID, lineID, qty); err != nil {
			if errors.Is(err, store.ErrOverReceive) || errors.Is(err, store.ErrValidation) {
				s.renderPurchaseOrder(w, r, po, http.StatusUnprocessableEntity, err.Error())
				return
			}
			if errors.Is(err, store.ErrPurchaseOrderNotFound) {
				http.NotFound(w, r)
				return
			}
			log.Printf("receive purchase order: %v", err)
			http.Error(w, "internal error", http.StatusInternalServerError)
			return
		}
		http.Redirect(w, r, "/purchase-orders/"+po.PublicID, http.StatusSeeOther)
	})(w, r)
}

// renderPurchaseOrders renders the list + create form at status.
func (s *Server) renderPurchaseOrders(w http.ResponseWriter, r *http.Request, st *store.Store, sc store.BranchScope, status int, errMsg, formConfirmationRef string) {
	orders, err := st.ListPurchaseOrders(r.Context(), sc)
	if err != nil {
		log.Printf("list purchase orders: %v", err)
		http.Error(w, "internal error", http.StatusInternalServerError)
		return
	}
	suppliers, _, _, err := st.ListSuppliers(r.Context(), 200, 0)
	if err != nil {
		log.Printf("list suppliers for purchase orders: %v", err)
		http.Error(w, "internal error", http.StatusInternalServerError)
		return
	}
	papers, err := st.ListPapers(r.Context())
	if err != nil {
		log.Printf("list papers for purchase orders: %v", err)
		http.Error(w, "internal error", http.StatusInternalServerError)
		return
	}
	token, err := s.sessionCSRFToken(r)
	if err != nil {
		http.Error(w, "internal error", http.StatusInternalServerError)
		return
	}
	data := purchaseOrdersPage{
		Error:               errMsg,
		CSRFToken:           token,
		FormConfirmationRef: formConfirmationRef,
	}
	for i := 1; i <= poLineSlots; i++ {
		data.LineSlots = append(data.LineSlots, i)
	}
	for _, po := range orders {
		data.Orders = append(data.Orders, poRow{
			SupplierName:    po.SupplierName,
			ConfirmationRef: po.ConfirmationRef,
			StatusLabel:     poStatusLabel(po.Status),
			Total:           po.Total.String(),
			CreatedAt:       formatInvoiceDate(po.CreatedAt),
			URL:             "/purchase-orders/" + po.PublicID,
		})
	}
	for _, sup := range suppliers {
		data.Suppliers = append(data.Suppliers, poSupplierOption{PublicID: sup.PublicID, Name: sup.Name})
	}
	for _, paper := range papers {
		data.Papers = append(data.Papers, poPaperOption{
			PublicID: paper.PublicID,
			Label:    fmt.Sprintf("%s %d جرام (%d×%d مم)", paper.Kind, paper.GSM, paper.WidthMM, paper.HeightMM),
		})
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.WriteHeader(status)
	_ = purchaseOrdersTemplate.Execute(w, data)
}

// renderPurchaseOrder renders one PO's detail page at status.
func (s *Server) renderPurchaseOrder(w http.ResponseWriter, r *http.Request, po store.PurchaseOrder, status int, errMsg string) {
	token, err := s.sessionCSRFToken(r)
	if err != nil {
		http.Error(w, "internal error", http.StatusInternalServerError)
		return
	}
	data := purchaseOrderPage{
		Error:           errMsg,
		SupplierName:    po.SupplierName,
		ConfirmationRef: po.ConfirmationRef,
		StatusLabel:     poStatusLabel(po.Status),
		Total:           po.Total.String(),
		CreatedAt:       formatInvoiceDate(po.CreatedAt),
		ReceiveURL:      "/purchase-orders/" + po.PublicID + "/receive",
		CSRFToken:       token,
	}
	for _, line := range po.Lines {
		remaining := line.QtyOrdered - line.QtyReceived
		data.Lines = append(data.Lines, poLineRow{
			PublicID:     line.PublicID,
			PaperLabel:   fmt.Sprintf("%s %d جرام", line.PaperKind, line.PaperGSM),
			QtyOrdered:   line.QtyOrdered,
			QtyReceived:  line.QtyReceived,
			QtyRemaining: remaining,
			UnitPrice:    line.UnitPrice.String(),
			LineTotal:    line.LineTotal().String(),
			CanReceive:   remaining > 0,
		})
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.WriteHeader(status)
	_ = purchaseOrderTemplate.Execute(w, data)
}
