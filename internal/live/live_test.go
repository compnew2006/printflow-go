// Tests for the SSE hub (Stage 6, Task L1): tenant+order keying,
// tenant feed, non-blocking publish, slow-subscriber drop, and
// idempotent unsubscribe.
//
// TDD: written before the implementation (RED first).
package live_test

import (
	"sync"
	"testing"
	"time"

	"printflow-go/internal/live"
)

// recv returns the next event on ch, failing after a timeout instead
// of hanging the suite.
func recv(t *testing.T, ch chan live.Event) live.Event {
	t.Helper()
	select {
	case ev := <-ch:
		return ev
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for event")
		return live.Event{}
	}
}

// recvNone asserts ch holds no event. Publish delivers synchronously
// into buffered channels, so by the time Publish returns any delivery
// is already queued — a non-blocking check is deterministic, no sleep.
func recvNone(t *testing.T, ch chan live.Event, what string) {
	t.Helper()
	select {
	case ev := <-ch:
		t.Fatalf("%s received unexpected event %+v", what, ev)
	default:
	}
}

// publishMustReturn fails if Publish blocks: the publisher (a stage
// transition in Task L2) must never wait on subscribers.
func publishMustReturn(t *testing.T, h *live.Hub, tenant string, ev live.Event) {
	t.Helper()
	done := make(chan struct{})
	go func() {
		h.Publish(tenant, ev)
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("Publish blocked")
	}
}

// TestHubDeliversToOrderAndFeed: two subscribers on the same order
// both receive, the tenant feed receives too, and other tenants /
// other orders receive nothing.
func TestHubDeliversToOrderAndFeed(t *testing.T) {
	h := live.NewHub()
	a1, unsubA1 := h.Subscribe("aa", "order-1")
	defer unsubA1()
	a2, unsubA2 := h.Subscribe("aa", "order-1")
	defer unsubA2()
	feed, unsubFeed := h.Subscribe("aa", "")
	defer unsubFeed()
	otherOrder, unsubOtherOrder := h.Subscribe("aa", "order-2")
	defer unsubOtherOrder()
	otherTenant, unsubOtherTenant := h.Subscribe("bb", "order-1")
	defer unsubOtherTenant()
	otherFeed, unsubOtherFeed := h.Subscribe("bb", "")
	defer unsubOtherFeed()

	ev := live.Event{OrderPublicID: "order-1", Stage: "طباعة", At: "2026-12-12T00:00:00Z", ByUser: 7}
	h.Publish("aa", ev)

	for name, ch := range map[string]chan live.Event{"a1": a1, "a2": a2, "feed": feed} {
		if got := recv(t, ch); got != ev {
			t.Fatalf("%s got %+v, want %+v", name, got, ev)
		}
	}
	recvNone(t, otherOrder, "other order")
	recvNone(t, otherTenant, "other tenant same order id")
	recvNone(t, otherFeed, "other tenant feed")
}

// TestHubPublishNoSubscribers: publishing with nobody listening (and
// to a tenant nobody subscribed to) returns immediately.
func TestHubPublishNoSubscribers(t *testing.T) {
	h := live.NewHub()
	publishMustReturn(t, h, "aa", live.Event{OrderPublicID: "order-1", Stage: "جديد"})
	ch, unsub := h.Subscribe("aa", "order-1")
	defer unsub()
	publishMustReturn(t, h, "bb", live.Event{OrderPublicID: "order-1", Stage: "جديد"})
	recvNone(t, ch, "subscriber of another tenant")
}

// TestHubSlowSubscriberDropped: a subscriber that never reads fills
// its buffer and further events are dropped for it — the publisher
// never blocks and a healthy subscriber still receives.
func TestHubSlowSubscriberDropped(t *testing.T) {
	h := live.NewHub()
	slow, unsubSlow := h.Subscribe("aa", "order-1")
	defer unsubSlow()
	fast, unsubFast := h.Subscribe("aa", "order-1")
	defer unsubFast()

	// Far more events than any documented buffer: if Publish blocked
	// on the slow subscriber this would hang and publishMustReturn
	// would fail the test.
	for i := 0; i < 200; i++ {
		publishMustReturn(t, h, "aa", live.Event{OrderPublicID: "order-1", Stage: "طباعة", ByUser: int64(i)})
		// Drain the fast subscriber so only the slow one is full.
		recv(t, fast)
	}

	// The slow subscriber kept at most its buffer; the rest dropped.
	kept := 0
	for {
		select {
		case <-slow:
			kept++
		default:
			if kept == 0 || kept >= 200 {
				t.Fatalf("slow subscriber kept %d of 200 events, want a bounded buffer (0 < kept < 200)", kept)
			}
			return
		}
	}
}

// TestHubUnsubscribeStopsDelivery: after unsubscribe no more events
// arrive, unsubscribing twice is safe, and other subscribers on the
// same key are unaffected.
func TestHubUnsubscribeStopsDelivery(t *testing.T) {
	h := live.NewHub()
	gone, unsubGone := h.Subscribe("aa", "order-1")
	stays, unsubStays := h.Subscribe("aa", "order-1")
	defer unsubStays()

	unsubGone()
	unsubGone() // idempotent: must not panic or disturb others

	h.Publish("aa", live.Event{OrderPublicID: "order-1", Stage: "تشطيب"})
	recvNone(t, gone, "unsubscribed subscriber")
	if got := recv(t, stays); got.Stage != "تشطيب" {
		t.Fatalf("remaining subscriber got stage %q, want تشطيب", got.Stage)
	}
}

// TestHubConcurrentUse exercises subscribe/publish/unsubscribe from
// many goroutines at once (run with -race): no data race, no panic,
// no deadlock.
func TestHubConcurrentUse(t *testing.T) {
	h := live.NewHub()
	var wg sync.WaitGroup
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for j := 0; j < 50; j++ {
				ch, unsub := h.Subscribe("aa", "order-1")
				h.Publish("aa", live.Event{OrderPublicID: "order-1", Stage: "طباعة"})
				select {
				case <-ch:
				default:
				}
				unsub()
			}
		}()
	}
	done := make(chan struct{})
	go func() {
		wg.Wait()
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(10 * time.Second):
		t.Fatal("concurrent hub use deadlocked")
	}
}
