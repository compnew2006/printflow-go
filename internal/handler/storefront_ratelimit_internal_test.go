package handler

import (
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
)

// TestStorefrontRateLimiterRefusalKeepsTenantBudget (P1 regression):
// a refusal on the FIRST budget (per-IP) must not reset the later
// tenant-global budget. ip=1, tenant=2: A accepted, A refused (IP
// cap), B accepted (tenant reaches 2), C refused (tenant cap). The
// old write-back stored the not-yet-computed (nil) tenant slice,
// deleting the tenant key, so C was wrongly accepted.
func TestStorefrontRateLimiterRefusalKeepsTenantBudget(t *testing.T) {
	s := &Server{StorefrontRateLimit: 1, StorefrontTenantRateLimit: 2}
	hit := func(ip string) bool {
		r := httptest.NewRequest(http.MethodPost, "/shop/legacy/request", nil)
		r.RemoteAddr = ip + ":1234"
		return s.storefrontRateLimited(r, "legacy")
	}
	if hit("192.0.2.1") {
		t.Fatal("A first submit rate-limited, want accepted")
	}
	if !hit("192.0.2.1") {
		t.Fatal("A second submit accepted, want refused (per-IP cap 1)")
	}
	if hit("192.0.2.2") {
		t.Fatal("B submit rate-limited, want accepted (tenant 2/2)")
	}
	if !hit("192.0.2.3") {
		t.Fatal("C submit accepted, want refused (tenant cap 2 not reset by A's refusal)")
	}
}

// TestStorefrontRateLimiterPrunesKeys: expired keys are deleted from
// the hit map, so one-off submitters cannot grow it without bound.
func TestStorefrontRateLimiterPrunesKeys(t *testing.T) {
	s := &Server{storefrontHits: make(map[string][]time.Time)}
	old := time.Now().Add(-2 * storefrontRateWindow)
	for i := 0; i < 2000; i++ {
		s.storefrontHits["ip|legacy|10.0.0."+string(rune(i))] = []time.Time{old}
	}
	r := httptest.NewRequest(http.MethodPost, "/shop/legacy/request", nil)
	r.RemoteAddr = "192.0.2.1:1234"
	if s.storefrontRateLimited(r, "legacy") {
		t.Fatal("first submit rate-limited")
	}
	if len(s.storefrontHits) > 4 {
		t.Fatalf("hit map not pruned: %d keys remain", len(s.storefrontHits))
	}
}
