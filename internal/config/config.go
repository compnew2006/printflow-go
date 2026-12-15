// Package config loads server configuration from environment variables,
// with double-click friendly defaults: loopback bind, and a random
// session secret generated once and persisted in DATA_DIR when the
// SESSION_SECRET environment variable is not set.
package config

import (
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

// Config holds the server configuration.
type Config struct {
	Host          string
	Port          string
	DataDir       string
	SessionSecret string
	// NoBrowser disables auto-opening the browser on startup
	// (PRINTFLOW_NO_BROWSER=1) — the only opt-out; opening is not
	// TTY-gated, so tests and headless servers must set it.
	NoBrowser bool
	// RobotsAllow opens /robots.txt crawling. Default false = deny
	// all; set PRINTFLOW_ROBOTS_ALLOW=1 only for a public marketing
	// site, never for the tenant app itself.
	RobotsAllow bool
}

// Load reads configuration from the environment.
// HOST defaults to "127.0.0.1" (local double-click safety; set
// HOST=0.0.0.0 to serve a network), PORT to "8080", DATA_DIR to
// "./data". SESSION_SECRET from the environment overrides; when
// unset, a random secret is generated once and persisted in
// DATA_DIR/session-secret (0600) and reused on restart.
func Load() (Config, error) {
	cfg := Config{
		Host:          envOrDefault("HOST", "127.0.0.1"),
		Port:          envOrDefault("PORT", "8080"),
		DataDir:       envOrDefault("DATA_DIR", "./data"),
		SessionSecret: os.Getenv("SESSION_SECRET"),
		NoBrowser:     envBool("PRINTFLOW_NO_BROWSER"),
		RobotsAllow:   envBool("PRINTFLOW_ROBOTS_ALLOW"),
	}
	if cfg.SessionSecret == "" {
		secret, err := loadOrCreateSecret(cfg.DataDir)
		if err != nil {
			return Config{}, err
		}
		cfg.SessionSecret = secret
	}
	return cfg, nil
}

func loadOrCreateSecret(dataDir string) (string, error) {
	if err := os.MkdirAll(dataDir, 0o755); err != nil {
		return "", fmt.Errorf("data dir: %w", err)
	}
	path := filepath.Join(dataDir, "session-secret")
	if b, err := os.ReadFile(path); err == nil {
		if s := strings.TrimSpace(string(b)); len(s) >= 32 {
			// Tighten a pre-existing loose file; the secret must
			// never be group/world readable.
			if info, serr := os.Stat(path); serr == nil && info.Mode().Perm() != 0o600 {
				if cerr := os.Chmod(path, 0o600); cerr != nil {
					return "", fmt.Errorf("tighten session secret permissions: %w", cerr)
				}
			}
			return s, nil
		}
		// Empty/short file (crash mid-write): regenerate below.
		_ = os.Remove(path)
	} else if !os.IsNotExist(err) {
		return "", fmt.Errorf("read session secret: %w", err)
	}
	var raw [32]byte
	if _, err := rand.Read(raw[:]); err != nil {
		return "", fmt.Errorf("generate session secret: %w", err)
	}
	secret := hex.EncodeToString(raw[:])
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		if os.IsExist(err) {
			b, rerr := os.ReadFile(path)
			if rerr != nil {
				return "", fmt.Errorf("read session secret: %w", rerr)
			}
			if s := strings.TrimSpace(string(b)); len(s) >= 32 {
				return s, nil
			}
			return "", fmt.Errorf("read session secret: existing file too short")
		}
		return "", fmt.Errorf("write session secret: %w", err)
	}
	if _, err := f.WriteString(secret + "\n"); err != nil {
		f.Close()
		return "", fmt.Errorf("write session secret: %w", err)
	}
	if err := f.Close(); err != nil {
		return "", fmt.Errorf("write session secret: %w", err)
	}
	return secret, nil
}

func envOrDefault(key, def string) string {
	if v := os.Getenv(key); v != "" {
		return v
	}
	return def
}

func envBool(key string) bool {
	switch os.Getenv(key) {
	case "1", "true", "TRUE", "yes", "YES":
		return true
	}
	return false
}
