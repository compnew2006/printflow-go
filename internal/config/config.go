// Package config loads server configuration from environment variables.
package config

import (
	"errors"
	"os"
)

// Config holds the server configuration.
type Config struct {
	Port          string
	DataDir       string
	SessionSecret string
	// RobotsAllow opens /robots.txt crawling (Task 38). Default
	// false = deny all; set PRINTFLOW_ROBOTS_ALLOW=1 only for a
	// public marketing site, never for the tenant app itself.
	RobotsAllow bool
}

// Load reads configuration from the environment.
// PORT defaults to "8080", DATA_DIR defaults to "./data".
// SESSION_SECRET is required and is read from the environment only.
func Load() (Config, error) {
	cfg := Config{
		Port:          envOrDefault("PORT", "8080"),
		DataDir:       envOrDefault("DATA_DIR", "./data"),
		SessionSecret: os.Getenv("SESSION_SECRET"),
		RobotsAllow:   envBool("PRINTFLOW_ROBOTS_ALLOW"),
	}
	if cfg.SessionSecret == "" {
		return Config{}, errors.New("SESSION_SECRET is required")
	}
	return cfg, nil
}

func envOrDefault(key, def string) string {
	if v := os.Getenv(key); v != "" {
		return v
	}
	return def
}

// envBool reports whether key is set to 1/true/yes (case-insensitive
// via the lower-case spellings operators actually use).
func envBool(key string) bool {
	switch os.Getenv(key) {
	case "1", "true", "TRUE", "yes", "YES":
		return true
	}
	return false
}
