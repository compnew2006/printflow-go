// Stage transitions (MT8): POST /work-orders/{publicID}/stage.
//
// The endpoint moves one work order between the six stages of the one
// shared state machine (workshop.Stages). The move itself is decided
// by workshop.ValidTransition; this handler only authenticates,
// CSRF-checks, permission-checks and calls the store.
package handler

import (
	"context"
	"database/sql"
	"errors"
	"log"
	"net/http"
	"strings"
	"time"

	"printflow-go/internal/auth"
	"printflow-go/internal/live"
	storemod "printflow-go/internal/store"
	"printflow-go/internal/workshop"
)

// transitionKeys are the three keys that may gate a stage move, one
// per moving role: the workshop moves forward, the designer moves
// تصميم → طباعة, management moves backward (gated on
// management.approve — approving a move back for rework). The handler
// accepts a user holding ANY of the three; workshop.ValidTransition
// then decides whether that role may make the requested move, so a
// workshop user holding workshop.transition still gets 403 on a
// backward move and a designer on any move but تصميم → طباعة.
var transitionKeys = [][2]string{
	{"workshop", "transition"},
	{"designer", "transition"},
	{"management", "approve"},
}

// TransitionHandler returns the POST /work-orders/{publicID}/stage
// endpoint for store.
//
// Wiring: wrap it with Server.RequireAuth (production wiring is
// WorkOrderStageTransition, Task 26, tracking.go, around the real
// branch-scoped store). The dual context keys were resolved in
// Task 32 — handler and middleware share the one canonical
// auth.WithUser key — so either RequireAuth now stores a user this
// handler can read.
//
// Checks, in order: POST only (405) → authenticated user (403 when
// the wrapper was skipped) → per-session CSRF, the same primitive as
// POST /logout (403) → a transition key (403) → stage field present
// (400) → order exists (404) → ValidTransition (403) → SetStage (500
// on error) → 303 PRG back to the tracking list (Task 26; MT8
// originally answered 200 with the new stage as the body, before the
// tracking page existed to return to).
//
// SSE (Task L2): a successful transition publishes the new stage to
// the live hub from this same handler, after SetStage — no transition
// without an event, and a failed transition publishes nothing.
// Publish is non-blocking by design (a slow subscriber drops the
// event and re-reads state), so it can never fail or stall the
// transition that already committed.
//
// ready_for_delivery: NOT set here. The flag rises when the stage
// becomes جاهز للتسليم (design doc §و) and lives on the real orders
// row, so the store's SetStage (Task 26) sets it — and clears it when
// the order leaves جاهز للتسليم.
func (s *Server) TransitionHandler(store workshop.OrderStageStore) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
			return
		}
		user := UserFromContext(r)
		if user == nil {
			renderForbidden403(w)
			return
		}
		if err := r.ParseForm(); err != nil {
			renderForbidden403(w)
			return
		}
		storedToken, err := s.sessionCSRFToken(r)
		if err != nil {
			http.Error(w, "internal error", http.StatusInternalServerError)
			return
		}
		if !auth.ValidateCSRF(storedToken, r.FormValue(auth.CSRFFormField)) {
			renderForbidden403(w)
			return
		}
		sqldb, err := s.sessionDB(r)
		if err != nil {
			http.Error(w, "internal error", http.StatusInternalServerError)
			return
		}
		if !holdsTransitionKey(sqldb, user) {
			renderForbidden403(w)
			return
		}
		publicID := r.PathValue("publicID")
		toStage := strings.TrimSpace(r.FormValue("stage"))
		if toStage == "" {
			http.Error(w, "stage is required", http.StatusBadRequest)
			return
		}
		fromStage, err := store.GetOrderStage(r.Context(), publicID)
		if errors.Is(err, sql.ErrNoRows) {
			http.Error(w, "not found", http.StatusNotFound)
			return
		}
		if err != nil {
			http.Error(w, "internal error", http.StatusInternalServerError)
			return
		}
		if !workshop.ValidTransition(fromStage, toStage, user.Role) {
			renderForbidden403(w)
			return
		}
		if err := store.SetStage(r.Context(), publicID, toStage, user.ID); err != nil {
			// BOM guard (item 4): insufficient stock blocks the
			// produced move with a user-facing 422, not a 500.
			if errors.Is(err, storemod.ErrValidation) {
				http.Error(w, err.Error(), http.StatusUnprocessableEntity)
				return
			}
			http.Error(w, "internal error", http.StatusInternalServerError)
			return
		}
		// Customer notification (Task F3): entering جاهز للتسليم
		// messages the customer on WhatsApp, after the move has
		// committed. The production store implements orderReadyNotifier
		// (tracking.go); fakes that do not simply skip it. A send
		// failure is logged inside and never blocks the transition.
		if toStage == "جاهز للتسليم" && fromStage != toStage {
			if n, ok := store.(interface {
				NotifyOrderReady(ctx context.Context, orderPublicID string, byUser int64)
			}); ok {
				n.NotifyOrderReady(r.Context(), publicID, user.ID)
			}
		}
		// Publish AFTER the stage committed, through the internal
		// liveHub() accessor (never the public Hub field — it may
		// be nil on a struct-literal Server). The tenant slug comes
		// from the session only. If the slug cannot be resolved the
		// transition still stands: log and redirect, never fail a
		// committed move because of the live feed.
		if slug, err := s.sessionTenantSlug(r); err != nil {
			log.Printf("stage transition publish tenant slug: %v", err)
		} else {
			s.liveHub().Publish(slug, live.Event{
				OrderPublicID: publicID,
				Stage:         toStage,
				At:            time.Now().UTC().Format(time.RFC3339),
				ByUser:        user.ID,
			})
		}
		http.Redirect(w, r, "/work-orders", http.StatusSeeOther)
	}
}

// holdsTransitionKey reports whether user holds any of the three
// transition keys. A permission-check error fails closed (false).
func holdsTransitionKey(sqldb *sql.DB, user *auth.User) bool {
	for _, key := range transitionKeys {
		ok, err := auth.HasPermission(sqldb, user, key[0], key[1])
		if err != nil {
			return false
		}
		if ok {
			return true
		}
	}
	return false
}
