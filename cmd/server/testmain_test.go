package main

import (
	"os"
	"testing"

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
