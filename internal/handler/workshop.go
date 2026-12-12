// Stage transitions (MT8): POST /work-orders/{publicID}/stage.
//
// The endpoint moves one work order between the six stages of the one
// shared state machine (workshop.Stages). The move itself is decided
// by workshop.ValidTransition; this handler only authenticates,
// CSRF-checks, permission-checks and calls the store.
package handler

import (
	"database/sql"
	"errors"
	"net/http"
	"strings"

	"printflow-go/internal/auth"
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
// Wiring (binding): wrap it with Server.RequireAuth — NOT
// middleware.RequireAuth — because this handler reads the user via
// handler.UserFromContext, and the two accessors store under different
// context keys (ledger: dual keys must be decided before the first
// route is wrapped; a handler wrapped with middleware.RequireAuth that
// reads via handler.UserFromContext gets nil). Production wiring is
// WorkOrderStageTransition (Task 26, tracking.go), which does exactly
// this around the real, branch-scoped store.
//
// Checks, in order: POST only (405) → authenticated user (403 when
// the wrapper was skipped) → per-session CSRF, the same primitive as
// POST /logout (403) → a transition key (403) → stage field present
// (400) → order exists (404) → ValidTransition (403) → SetStage (500
// on error) → 303 PRG back to the tracking list (Task 26; MT8
// originally answered 200 with the new stage as the body, before the
// tracking page existed to return to).
//
// SSE: a successful transition publishes nothing here. Stage 6 Task L2
// adds the publish call to the SSE hub; the hub does not exist yet and
// this handler must not invent a publisher.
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
			http.Error(w, "forbidden", http.StatusForbidden)
			return
		}
		if err := r.ParseForm(); err != nil {
			http.Error(w, "forbidden", http.StatusForbidden)
			return
		}
		storedToken, err := s.sessionCSRFToken(r)
		if err != nil {
			http.Error(w, "internal error", http.StatusInternalServerError)
			return
		}
		if !auth.ValidateCSRF(storedToken, r.FormValue(auth.CSRFFormField)) {
			http.Error(w, "forbidden", http.StatusForbidden)
			return
		}
		sqldb, err := s.sessionDB(r)
		if err != nil {
			http.Error(w, "internal error", http.StatusInternalServerError)
			return
		}
		if !holdsTransitionKey(sqldb, user) {
			http.Error(w, "forbidden", http.StatusForbidden)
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
			http.Error(w, "forbidden", http.StatusForbidden)
			return
		}
		if err := store.SetStage(r.Context(), publicID, toStage, user.ID); err != nil {
			http.Error(w, "internal error", http.StatusInternalServerError)
			return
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
