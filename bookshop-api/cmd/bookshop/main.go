// Command bookshop is the BookShop server: one static binary serving the API
// and, once built, the embedded web client.
package main

import (
	"context"
	"log/slog"
	"os"
	"os/signal"
	"syscall"

	"github.com/bookshop-app/bookshop/internal/config"
)

// version is injected at build time.
var version = "dev"

func main() {
	if err := runMain(); err != nil {
		slog.Error("startup failed", "error", err)
		os.Exit(1)
	}
}

// runMain loads the configuration, installs signal handling and runs the server.
func runMain() error {
	cfg, err := config.Load()
	if err != nil {
		// Configuration is validated at startup and fails fast: an unreachable
		// content root would make every scan silently find nothing, which is
		// the mass-delete scenario the scan guard exists to prevent.
		return err
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	return run(ctx, cfg)
}
