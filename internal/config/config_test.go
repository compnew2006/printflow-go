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

func TestResolveDataDir(t *testing.T) {
	cwd := t.TempDir()
	exeDir := t.TempDir()
	// Env always wins.
	if got := config.ResolveDataDir("/custom/data", cwd, exeDir); got != "/custom/data" {
		t.Fatalf("env: %q", got)
	}
	// No existing ./data: anchor next to the executable (double-click
	// from any working directory finds the same data).
	if got, want := config.ResolveDataDir("", cwd, exeDir), filepath.Join(exeDir, "data"); got != want {
		t.Fatalf("exe anchor: %q want %q", got, want)
	}
	// An empty/unrelated ./data does NOT win: only real PrintFlow
	// data (system.db marker) counts as migration data.
	if err := os.MkdirAll(filepath.Join(cwd, "data"), 0o755); err != nil {
		t.Fatal(err)
	}
	if got, want := config.ResolveDataDir("", cwd, exeDir), filepath.Join(exeDir, "data"); got != want {
		t.Fatalf("empty cwd data must not hijack: %q want %q", got, want)
	}
	// Existing ./data with system.db wins (migration safety).
	if err := os.WriteFile(filepath.Join(cwd, "data", "system.db"), []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	if got, want := config.ResolveDataDir("", cwd, exeDir), filepath.Join(cwd, "data"); got != want {
		t.Fatalf("existing cwd data: %q want %q", got, want)
	}
}

func TestResolveDataDirTempExeFallsBackToCwd(t *testing.T) {
	cwd := t.TempDir()
	// go run / go test put the binary under the OS temp dir; anchoring
	// there would scatter data into temp. Fall back to ./data.
	exeDir := filepath.Join(os.TempDir(), "go-build123", "b001", "exe")
	if got, want := config.ResolveDataDir("", cwd, exeDir), filepath.Join(cwd, "data"); got != want {
		t.Fatalf("temp exe: %q want %q", got, want)
	}
	// A regular file named data in cwd is not a data dir.
	cwd2 := t.TempDir()
	exeDir2 := t.TempDir()
	if err := os.WriteFile(filepath.Join(cwd2, "data"), []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	if got, want := config.ResolveDataDir("", cwd2, exeDir2), filepath.Join(exeDir2, "data"); got != want {
		t.Fatalf("file not dir: %q want %q", got, want)
	}
}

func TestResolveDataDirGoBuildOutsideTemp(t *testing.T) {
	cwd := t.TempDir()
	// macOS temp is symlinked (/var -> /private/var) and GOTMPDIR can
	// live outside OS temp: a go-build<digits> segment anywhere marks
	// a go run / go test build dir.
	for _, exeDir := range []string{
		"/private/var/folders/xx/T/go-build123456/b001/exe",
		"/home/dev/gotmp/go-build987/b001/exe",
	} {
		if got, want := config.ResolveDataDir("", cwd, exeDir), filepath.Join(cwd, "data"); got != want {
			t.Fatalf("%s: %q want %q", exeDir, got, want)
		}
	}
	// A folder merely starting with go-build but no digits is real.
	exeDir := filepath.Join(t.TempDir(), "go-builder")
	if got, want := config.ResolveDataDir("", cwd, exeDir), filepath.Join(exeDir, "data"); got != want {
		t.Fatalf("go-builder: %q want %q", got, want)
	}
}
