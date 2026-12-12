package main

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"printflow-go/internal/db"
	"printflow-go/internal/tenant"
)

// runSeedDemoCommand runs the real server binary with -seed-demo
// (plus any extra flags) against dataDir, PF_* env stripped like
// runSeedCommand: -seed-demo must need only PF_TENANT_SLUG.
func runSeedDemoCommand(t *testing.T, bin, dataDir string, env []string, extraFlags ...string) (string, error) {
	t.Helper()
	cmd := exec.Command(bin, append([]string{"-seed-demo"}, extraFlags...)...)
	base := []string{}
	for _, kv := range os.Environ() {
		if strings.HasPrefix(kv, "PF_") || strings.HasPrefix(kv, "SESSION_SECRET=") {
			continue
		}
		base = append(base, kv)
	}
	cmd.Env = append(base, "DATA_DIR="+dataDir)
	cmd.Env = append(cmd.Env, env...)
	out, err := cmd.CombinedOutput()
	return string(out), err
}

// TestSeedDemoCommandSeedsTenantAndExits proves `server -seed-demo`
// end to end (Task 37): missing slug fails, an unknown tenant fails
// creating nothing, a valid run seeds the audit totals into the
// provisioned tenant (its owner user does not block seeding) and
// exits without serving, a re-run is a no-op success, and combining
// -seed with -seed-demo is refused.
func TestSeedDemoCommandSeedsTenantAndExits(t *testing.T) {
	dataDir := filepath.Join(t.TempDir(), "data")
	if err := os.MkdirAll(dataDir, 0o755); err != nil {
		t.Fatal(err)
	}
	sysdb, err := db.OpenSystem(filepath.Join(dataDir, "system.db"))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := tenant.Provision(sysdb, dataDir, "Tenant A", "aa", "default", "admin-a", "pass-a"); err != nil {
		t.Fatal(err)
	}
	if err := sysdb.Close(); err != nil {
		t.Fatal(err)
	}
	bin := buildServerBinary(t)

	// Missing PF_TENANT_SLUG -> exit 1 naming it.
	out, err := runSeedDemoCommand(t, bin, dataDir, nil)
	if err == nil || !strings.Contains(out, "PF_TENANT_SLUG") {
		t.Fatalf("-seed-demo with no env: err=%v output=%s, want exit 1 naming PF_TENANT_SLUG", err, out)
	}

	// Unknown tenant -> exit 1, no tenant file created.
	out, err = runSeedDemoCommand(t, bin, dataDir, []string{"PF_TENANT_SLUG=nope"})
	if err == nil || !strings.Contains(out, "nope") {
		t.Fatalf("-seed-demo unknown tenant: err=%v output=%s, want exit 1 naming the slug", err, out)
	}
	if _, err := os.Stat(filepath.Join(dataDir, "tenants", "nope")); !os.IsNotExist(err) {
		t.Errorf("-seed-demo unknown tenant created a tenant directory (stat err = %v)", err)
	}

	// -seed and -seed-demo together -> refused before doing anything.
	out, err = runSeedDemoCommand(t, bin, dataDir,
		[]string{"PF_TENANT_SLUG=aa", "PF_ADMIN_LOGIN=boss", "PF_ADMIN_PASSWORD=x"}, "-seed")
	if err == nil || !strings.Contains(out, "mutually exclusive") {
		t.Fatalf("-seed-demo -seed together: err=%v output=%s, want refusal", err, out)
	}

	// Valid run -> exit 0, names the tenant, does not serve.
	out, err = runSeedDemoCommand(t, bin, dataDir, []string{"PF_TENANT_SLUG=aa"})
	if err != nil {
		t.Fatalf("-seed-demo valid: %v; output: %s", err, out)
	}
	if !strings.Contains(out, "seeded demo data for tenant aa") {
		t.Errorf("-seed-demo output = %q, want it to name the tenant", out)
	}

	// Audit totals landed in the tenant DB; activity is attributed
	// to the provisioned owner (user_id != 0).
	tdb, err := db.Open(filepath.Join(dataDir, "tenants", "aa", "app.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer tdb.Close()
	var customers int
	var opening int64
	if err := tdb.QueryRow("SELECT COUNT(*), COALESCE(SUM(balance),0) FROM customers").Scan(&customers, &opening); err != nil {
		t.Fatal(err)
	}
	// Stored balances are OPENING balances: audit reconciled debt
	// 6,027,000 − seeded finalised invoice grands 8,282,100 (the
	// reconciled total is pinned in internal/seed's tests).
	if customers != 15 || opening != -2255100 {
		t.Errorf("seeded customers = %d / opening %d piasters, want 15 / -2255100", customers, opening)
	}
	var activity, unattributed int
	if err := tdb.QueryRow(
		"SELECT COUNT(*), COALESCE(SUM(user_id = 0),0) FROM activity_log",
	).Scan(&activity, &unattributed); err != nil {
		t.Fatal(err)
	}
	if activity != 77 || unattributed != 0 {
		t.Errorf("seeded activity = %d rows / %d unattributed, want 77 / 0 (owner exists)", activity, unattributed)
	}

	// Re-run -> no-op success, totals unchanged.
	out, err = runSeedDemoCommand(t, bin, dataDir, []string{"PF_TENANT_SLUG=aa"})
	if err != nil {
		t.Fatalf("-seed-demo re-run: %v; output: %s", err, out)
	}
	if err := tdb.QueryRow("SELECT COUNT(*) FROM customers").Scan(&customers); err != nil {
		t.Fatal(err)
	}
	if customers != 15 {
		t.Errorf("customers after re-run = %d, want unchanged 15", customers)
	}
}
