package main

import (
	"os"
	"testing"
	"time"

	"printflow-go/internal/auth"
)

// TestMain lowers bcrypt to MinCost for this test binary only:
// seeding + logging in hundreds of users at production cost 12
// pushed the handler package past go test's 10-minute timeout
// (Instinct finding هـ, 2026-12-14). Production stays cost 12;
// internal/auth tests pin that default.
func TestMain(m *testing.M) {
	auth.SetBcryptCostForTests(4) // bcrypt.MinCost
	code := m.Run()
	if scenarioBinDir != "" {
		os.RemoveAll(scenarioBinDir)
	}
	os.Exit(code)
}

// The cold-cache build bound must stay comfortably above the old
// 120s that Instinct flagged as tight on a fresh CI runner (#174).
func TestScenarioBuildTimeoutColdCacheHeadroom(t *testing.T) {
	if scenarioBuildTimeout < 300*time.Second {
		t.Fatalf("scenarioBuildTimeout = %v, want >= 300s for cold-cache builds", scenarioBuildTimeout)
	}
}
