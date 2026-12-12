// Package live is the in-process SSE hub for live order updates
// (Stage 6, Task L1, ADR-8): stage transitions publish an Event,
// browsers subscribed through GET /events receive it. Stdlib only,
// no WebSocket, no external dependency.
//
// An Event carries the stage only — never prices, customer data, or
// anything else — so the same frame is safe for the workshop, the
// designer, and management (the workshop-safe rule from MT8).
//
// Subscribers are keyed by tenant: an order subscription
// (tenant + order public id) and the tenant tracking feed (tenant +
// "*"). Publish delivers to both keys and NEVER blocks: a subscriber
// whose buffer is full simply misses that event (the tracking page
// re-reads state on the next event or reload; a stuck browser tab
// must never stall a stage transition).
package live

import "sync"

// Event is one live stage change. At is an RFC3339 timestamp string
// set by the publisher; ByUser is the user who moved the stage.
type Event struct {
	OrderPublicID string `json:"order_public_id"`
	Stage         string `json:"stage"`
	At            string `json:"at"`
	ByUser        int64  `json:"by_user"`
}

// subscriberBuffer is each subscriber channel's capacity. 16 events
// absorb a burst of stage moves while a browser is briefly busy;
// beyond that the slow subscriber drops events (see Publish) rather
// than growing memory or blocking the publisher.
const subscriberBuffer = 16

// feedKey is the order-key part of a tenant tracking-feed
// subscription: every order event in the tenant.
const feedKey = "*"

// Hub is the subscriber registry. The zero value is not usable;
// construct with NewHub. All methods are concurrency-safe.
type Hub struct {
	mu   sync.RWMutex
	subs map[string][]chan Event
}

// NewHub returns an empty Hub.
func NewHub() *Hub {
	return &Hub{subs: make(map[string][]chan Event)}
}

// key is the subscription key: tenant slug and order public id joined
// by a NUL byte, which neither a slug nor a public id can contain, so
// keys from different tenants can never collide.
func key(tenantSlug, orderPublicID string) string {
	return tenantSlug + "\x00" + orderPublicID
}

// Subscribe registers a subscriber for one order in a tenant, or for
// the tenant's whole tracking feed when orderPublicID is "" (or "*").
// It returns the event channel and an unsubscribe function.
//
// The caller must call unsubscribe when done (client disconnect):
// it removes the channel from the registry so no goroutine or memory
// leaks, and it is idempotent — calling it twice is safe. The
// channel is deliberately never closed: Publish snapshots subscriber
// channels and sends after releasing the lock, so closing could race
// a concurrent send into a panic. After unsubscribe no further
// events are delivered; events already buffered may still be read.
func (h *Hub) Subscribe(tenantSlug, orderPublicID string) (chan Event, func()) {
	if orderPublicID == "" {
		orderPublicID = feedKey
	}
	k := key(tenantSlug, orderPublicID)
	ch := make(chan Event, subscriberBuffer)
	h.mu.Lock()
	h.subs[k] = append(h.subs[k], ch)
	h.mu.Unlock()

	var once sync.Once
	unsubscribe := func() {
		once.Do(func() {
			h.mu.Lock()
			defer h.mu.Unlock()
			subs := h.subs[k]
			for i, sub := range subs {
				if sub == ch {
					subs = append(subs[:i], subs[i+1:]...)
					break
				}
			}
			if len(subs) == 0 {
				delete(h.subs, k)
			} else {
				h.subs[k] = subs
			}
		})
	}
	return ch, unsubscribe
}

// Publish delivers ev to the order's subscribers and to the tenant
// feed's subscribers in tenantSlug — and nowhere else: another
// tenant's subscribers, even on the same order public id, receive
// nothing.
//
// Publish never blocks. Delivery is a non-blocking send into each
// subscriber's buffered channel; a slow subscriber with a full
// buffer drops this event. Publishing with no subscribers is a
// no-op. A subscriber holding both an order subscription and a feed
// subscription receives the event once per subscription.
func (h *Hub) Publish(tenantSlug string, ev Event) {
	orderKey := key(tenantSlug, ev.OrderPublicID)
	feed := key(tenantSlug, feedKey)

	// Snapshot under the read lock, send after releasing it: sends
	// never block (select/default), but holding no lock keeps a
	// concurrent Subscribe/unsubscribe from ever waiting on delivery.
	h.mu.RLock()
	targets := make([]chan Event, 0, len(h.subs[orderKey])+len(h.subs[feed]))
	targets = append(targets, h.subs[orderKey]...)
	if feed != orderKey {
		// An event with no order id (or "*") keys onto the feed
		// itself; deliver once, not twice.
		targets = append(targets, h.subs[feed]...)
	}
	h.mu.RUnlock()

	for _, ch := range targets {
		select {
		case ch <- ev:
		default:
			// Slow subscriber: drop the event for this channel
			// only. The publisher and every other subscriber
			// are unaffected.
		}
	}
}
