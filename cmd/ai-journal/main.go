// Command ai-journal is a private, local-first journal server.
package main

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"os/signal"
	"strconv"
	"syscall"
	"time"
)

func main() {
	if len(os.Args) != 2 || os.Args[1] != "serve" {
		fmt.Fprintln(os.Stderr, "usage: ai-journal serve\n\nEnvironment:\n  DATA_DIR           data directory (default ./data)\n  AI_JOURNAL_PORT    port on 127.0.0.1 (default 47421)")
		os.Exit(2)
	}

	// Files this process creates are private to the user, whatever the caller's umask.
	syscall.Umask(0o077)

	cfg, err := configFromEnv(os.Getenv)
	if err != nil {
		fmt.Fprintln(os.Stderr, "ai-journal:", err)
		os.Exit(2)
	}
	log := slog.New(slog.NewTextHandler(os.Stderr, nil))

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	if err := serve(ctx, cfg, log, nil); err != nil {
		log.Error("server stopped", "error", err)
		os.Exit(1)
	}
}

type config struct {
	dataDir string
	port    int // 0 picks a free port; only tests use that
	// idleTimeout is the auto-lock delay; 0 means the default. Tests only.
	idleTimeout time.Duration
}

const defaultPort = 47421

func configFromEnv(getenv func(string) string) (config, error) {
	cfg := config{dataDir: "./data", port: defaultPort}
	if v := getenv("DATA_DIR"); v != "" {
		cfg.dataDir = v
	}
	if v := getenv("AI_JOURNAL_PORT"); v != "" {
		p, err := strconv.Atoi(v)
		if err != nil || p < 1 || p > 65535 {
			return config{}, errors.New("AI_JOURNAL_PORT must be a number from 1 to 65535")
		}
		cfg.port = p
	}
	return cfg, nil
}
