package config_test

import (
	"os"
	"path/filepath"
	"testing"

	"printflow-go/internal/config"
)

func TestLoadGeneratesAndPersistsSessionSecret(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("DATA_DIR", dir)
	t.Setenv("SESSION_SECRET", "")
	t.Setenv("HOST", "")
	t.Setenv("PORT", "")
	cfg, err := config.Load()
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Host != "127.0.0.1" || cfg.Port != "8080" || len(cfg.SessionSecret) < 32 {
		t.Fatalf("cfg=%+v", cfg)
	}
	info, err := os.Stat(filepath.Join(dir, "session-secret"))
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm() != 0o600 {
		t.Fatalf("perm=%o", info.Mode().Perm())
	}
	cfg2, err := config.Load()
	if err != nil || cfg2.SessionSecret != cfg.SessionSecret {
		t.Fatalf("reuse %v %+v", err, cfg2)
	}
}

func TestLoadEnvOverrides(t *testing.T) {
	t.Setenv("DATA_DIR", t.TempDir())
	t.Setenv("SESSION_SECRET", "env-secret")
	t.Setenv("HOST", "0.0.0.0")
	t.Setenv("PRINTFLOW_NO_BROWSER", "1")
	cfg, err := config.Load()
	if err != nil {
		t.Fatal(err)
	}
	if cfg.SessionSecret != "env-secret" || cfg.Host != "0.0.0.0" || !cfg.NoBrowser {
		t.Fatalf("cfg=%+v", cfg)
	}
	if _, err := os.Stat(filepath.Join(cfg.DataDir, "session-secret")); !os.IsNotExist(err) {
		t.Fatalf("env secret should not write file: %v", err)
	}
}

func TestLoadTightensExistingSecretPerms(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("DATA_DIR", dir)
	t.Setenv("SESSION_SECRET", "")
	path := filepath.Join(dir, "session-secret")
	if err := os.WriteFile(path, []byte("0123456789abcdef0123456789abcdef0123456789abcdef\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	cfg, err := config.Load()
	if err != nil {
		t.Fatal(err)
	}
	if len(cfg.SessionSecret) < 32 {
		t.Fatalf("secret %q", cfg.SessionSecret)
	}
	info, _ := os.Stat(path)
	if info.Mode().Perm() != 0o600 {
		t.Fatalf("perm=%o want 600", info.Mode().Perm())
	}
}
