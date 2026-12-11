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

	reg := tenant.NewRegistry(systemDB, cfg.DataDir)
	srv := handler.NewWithRegistry(reg)

	mux := http.NewServeMux()
	mux.HandleFunc("/", srv.Home)
	mux.HandleFunc("/login", srv.Login)
	mux.HandleFunc("/logout", srv.Logout)

	// Listen first (not ListenAndServe) so PORT=0 works and the real
	// bound address can be printed.
	listener, err := net.Listen("tcp", ":"+cfg.Port)
	if err != nil {
		fmt.Fprintf(os.Stderr, "listen: %v\n", err)
		os.Exit(1)
	}
	fmt.Printf("PrintFlow Go listening on %s\n", listener.Addr())
	if err := http.Serve(listener, mux); err != nil {
		fmt.Fprintf(os.Stderr, "serve: %v\n", err)
		os.Exit(1)
	}
}
