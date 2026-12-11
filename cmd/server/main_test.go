package main

import (
	"testing"

	"printflow-go/internal/config"
)

func TestConfigDefaults(t *testing.T) {
	t.Setenv("PORT", "")
	t.Setenv("DATA_DIR", "")
	// SESSION_SECRET is required by config.Load; the brief's test does not
	// set it, so set a dummy value here to exercise the defaults under test.
	t.Setenv("SESSION_SECRET", "test-secret")
	cfg, err := config.Load()
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if cfg.Port != "8080" || cfg.DataDir != "./data" {
		t.Fatalf("defaults: %+v", cfg)
	}
}
