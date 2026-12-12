// Live order updates over Server-Sent Events (Stage 6, Tasks L1+L2,
// ADR-8): GET /events streams stage changes from the live.Hub to the
// browser (EventSource, same origin). Stage transitions publish to
// the hub inside TransitionHandler (Task L2, workshop.go); the
// browser client re-reads GET /orders/{publicID}/status-fragment on
// each event instead of trusting the payload (tracking.go).
//
//   - Session auth required (RequireAuth: anon -> 302 /login, a
//     must-change user -> /change-password, like every protected
//     page). A super-admin session has no tenant and gets the same
//     403 as the tracking page.
//   - The tenant slug comes from the session ONLY — never from the
//     query — so no ?tenant= trick can subscribe to another tenant.
//   - ?order=<public_id> subscribes to one order: it must exist in
//     the session tenant and inside the caller's branch scope, else
//     a generic 404 with no data (unknown, cross-tenant, and
//     other-branch orders are indistinguishable, like the
//     stage-transition endpoint). Without the param the subscription
//     is the tenant tracking feed, and each event is branch-filtered
//     before writing so the feed cannot bypass the tracking list's
//     branch scope.
//   - Frames carry the stage only (live.Event has no pricing fields
//     at all), so the stream is workshop-safe for every role.
//   - A heartbeat comment every EventsHeartbeat (30s default) keeps
//     the idle stream alive; client disconnect (request context
//     done) unsubscribes and returns.
//
// RequireCSRF only gates POST, so GET /events passes through it
// untouched. CSP needs no change: EventSource is governed by
// connect-src, which falls back to the existing default-src 'self',
// and the stream is same-origin.
package handler

import (
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net/http"
	"time"

	"printflow-go/internal/auth"
	"printflow-go/internal/live"
	"printflow-go/internal/store"
)

// Events serves GET /events and GET /events?order=<public_id>.
func (s *Server) Events(w http.ResponseWriter, r *http.Request) {
	s.RequireAuth(func(w http.ResponseWriter, r *http.Request) {
		st, sqldb, ok := s.trackingStore(w, r)
		if !ok {
			return
		}
		slug, err := s.sessionTenantSlug(r)
		if err != nil {
			log.Printf("events tenant slug: %v", err)
			http.Error(w, "internal error", http.StatusInternalServerError)
			return
		}
		sc, ok := sessionBranchScope(w, r, sqldb)
		if !ok {
			return
		}

		orderID := r.URL.Query().Get("order")
		if orderID != "" {
			branchID, err := st.OrderBranch(r.Context(), orderID)
			if errors.Is(err, sql.ErrNoRows) || (err == nil && !sc.CrossBranch && branchID != sc.BranchID) {
				// Unknown, cross-tenant (not in this tenant's
				// DB at all), or another branch's order: one
				// generic 404, no data, no hint which.
				http.Error(w, "not found", http.StatusNotFound)
				return
			}
			if err != nil {
				log.Printf("events order branch: %v", err)
				http.Error(w, "internal error", http.StatusInternalServerError)
				return
			}
		}

		flusher, ok := w.(http.Flusher)
		if !ok {
			http.Error(w, "internal error", http.StatusInternalServerError)
			return
		}

		ch, unsubscribe := s.liveHub().Subscribe(slug, orderID)
		defer unsubscribe()

		h := w.Header()
		h.Set("Content-Type", "text/event-stream")
		h.Set("Cache-Control", "no-cache")
		// Defeat proxy buffering (nginx) so frames arrive live.
		h.Set("X-Accel-Buffering", "no")
		w.WriteHeader(http.StatusOK)
		// Initial comment: proves the stream is open (and flushes
		// the headers) before the first real event.
		if _, err := fmt.Fprint(w, ": connected\n\n"); err != nil {
			return
		}
		flusher.Flush()

		heartbeat := s.EventsHeartbeat
		if heartbeat <= 0 {
			heartbeat = defaultEventsHeartbeat
		}
		ticker := time.NewTicker(heartbeat)
		defer ticker.Stop()

		for {
			select {
			case <-r.Context().Done():
				// Client disconnect: the deferred unsubscribe
				// removes the subscription; nothing leaks.
				return
			case <-ticker.C:
				if _, err := fmt.Fprint(w, ": heartbeat\n\n"); err != nil {
					return
				}
				flusher.Flush()
			case ev := <-ch:
				if orderID == "" && !feedEventVisible(r, st, sc, ev) {
					// Tenant feed, other branch's order (or an
					// order that no longer exists): filtered
					// out, fail closed.
					continue
				}
				if err := writeStageFrame(w, ev); err != nil {
					return
				}
				flusher.Flush()
			}
		}
	})(w, r)
}

// feedEventVisible reports whether a tenant-feed event is inside the
// caller's branch scope. Order subscriptions are validated once at
// subscribe time instead (an order's branch does not change), so
// this runs only for the feed. An unknown order is not visible:
// fail closed rather than stream an event we cannot scope.
func feedEventVisible(r *http.Request, st *store.Store, sc store.BranchScope, ev live.Event) bool {
	if sc.CrossBranch {
		return true
	}
	branchID, err := st.OrderBranch(r.Context(), ev.OrderPublicID)
	return err == nil && branchID == sc.BranchID
}

// writeStageFrame writes one stage event frame:
// "event: stage\ndata: {json}\n\n". The payload is encoding/json
// output — never manual string building with user data — and
// live.Event carries no pricing fields, so nothing price-like can
// reach the browser.
func writeStageFrame(w http.ResponseWriter, ev live.Event) error {
	data, err := json.Marshal(ev)
	if err != nil {
		return err
	}
	_, err = fmt.Fprintf(w, "event: stage\ndata: %s\n\n", data)
	return err
}

// sessionTenantSlug returns the tenant slug stored on the session —
// the ONLY source of the tenant for /events, never the request. In
// registry mode the registry resolves it from the session row; in
// legacy single-DB mode there is one tenant and the slug is ""
// (the login slug field is ignored there, like everywhere else).
// Callers run behind RequireAuth + trackingStore, so a live tenant
// session is already established.
func (s *Server) sessionTenantSlug(r *http.Request) (string, error) {
	if s.Reg == nil {
		return "", nil
	}
	c, err := r.Cookie(auth.SessionCookieName)
	if err != nil || c.Value == "" {
		return "", errors.New("no session cookie")
	}
	_, slug, err := s.Reg.SessionDB(c.Value)
	return slug, err
}
