// Command server is the PrintFlow Go server entrypoint.
package main

import (
	"fmt"
	"net"
	"net/http"
	"os"
	"path/filepath"

	"printflow-go/internal/config"
	"printflow-go/internal/db"
	"printflow-go/internal/handler"
	"printflow-go/internal/seed"
	"printflow-go/internal/tenant"
)

func main() {
	cfg, err := config.Load()
	if err != nil {
		fmt.Fprintf(os.Stderr, "config: %v\n", err)
		os.Exit(1)
	}
	if err := os.MkdirAll(cfg.DataDir, 0o755); err != nil {
		fmt.Fprintf(os.Stderr, "data dir: %v\n", err)
		os.Exit(1)
	}
	systemDB, err := db.OpenSystem(filepath.Join(cfg.DataDir, "system.db"))
	if err != nil {
		fmt.Fprintf(os.Stderr, "system db: %v\n", err)
		os.Exit(1)
	}
	defer systemDB.Close()

	// First super-admin bootstrap (FIX-BOOT, HANDOFF §7): on an empty
	// system DB, PRINTFLOW_ADMIN_PASSWORD creates login "admin" with a
	// forced password change at first login. Once any super-admin
	// exists the env password is ignored (never a reset). The password
	// itself is never logged.
	adminPassword := os.Getenv("PRINTFLOW_ADMIN_PASSWORD")
	created, err := seed.BootstrapSuperAdmin(systemDB, adminPassword)
	if err != nil {
		fmt.Fprintf(os.Stderr, "bootstrap super-admin: %v\n", err)
		os.Exit(1)
	}
	if created {
		fmt.Println("created first super-admin \"admin\" from PRINTFLOW_ADMIN_PASSWORD; password change forced at first login")
	} else if adminPassword == "" {
		var superAdmins int
		if err := systemDB.QueryRow("SELECT COUNT(*) FROM super_admins").Scan(&superAdmins); err != nil {
			fmt.Fprintf(os.Stderr, "bootstrap super-admin: check existing super-admins: %v\n", err)
			os.Exit(1)
		}
		if superAdmins == 0 {
			fmt.Fprintln(os.Stderr, "warning: no super-admin exists and PRINTFLOW_ADMIN_PASSWORD is not set; set PRINTFLOW_ADMIN_PASSWORD and restart to create the first super-admin (login \"admin\")")
		}
	}

	reg := tenant.NewRegistry(systemDB, cfg.DataDir)
	srv := handler.NewWithRegistry(reg)

	mux := http.NewServeMux()
	// Home matches ONLY "/" (Go 1.22+ exact-match pattern): the plain
	// "/" pattern is a catch-all, so unmatched paths (including the
	// browser's automatic /favicon.ico) would land on Home and its
	// redirect to /login — rotating the login CSRF token and breaking
	// a form already open in the browser (Instinct finding 2 [P0]).
	mux.HandleFunc("GET /{$}", srv.Home)
	mux.HandleFunc("GET /favicon.ico", handler.Favicon)
	mux.HandleFunc("/login", srv.Login)
	mux.HandleFunc("/logout", srv.Logout)
	mux.HandleFunc("/change-password", srv.ChangePassword)
	// Tenant-admin (super-admin only, enforced by the handlers'
	// requireSuperAdmin). These were missing from the router, so
	// /admin/tenants 404'd from the normal run command even after a
	// super-admin login (FIX-WIRE, Instinct Stage 1A blocker 1).
	mux.HandleFunc("/admin/tenants", srv.AdminTenants)
	mux.HandleFunc("/admin/tenants/{slug}/limits", srv.AdminTenantLimits)
	mux.HandleFunc("/admin/tenants/{slug}/suspend", srv.AdminTenantSuspend)

	// Listen first (not ListenAndServe) so PORT=0 works and the real
	// bound address can be printed.
	listener, err := net.Listen("tcp", ":"+cfg.Port)
	if err != nil {
		fmt.Fprintf(os.Stderr, "listen: %v\n", err)
		os.Exit(1)
	}
	fmt.Printf("PrintFlow Go listening on %s\n", listener.Addr())
	// Router-wide CSRF (Task 8): every POST must carry a valid token.
	// RequireCSRF acts only on POST, so wrapping the whole mux is
	// safe — GETs (including /favicon.ico) pass through untouched.
	if err := http.Serve(listener, srv.RequireCSRF(mux)); err != nil {
		fmt.Fprintf(os.Stderr, "serve: %v\n", err)
		os.Exit(1)
	}
}
