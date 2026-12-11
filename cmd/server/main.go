// Command server is the PrintFlow Go server entrypoint.
package main

import (
	"fmt"
	"os"

	"printflow-go/internal/config"
)

func main() {
	cfg, err := config.Load()
	if err != nil {
		fmt.Fprintf(os.Stderr, "config: %v\n", err)
		os.Exit(1)
	}
	fmt.Printf("PrintFlow Go listening on port %s\n", cfg.Port)
}
