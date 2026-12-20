package main

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"time"

	"github.com/priyan-ssh/ai-journal/internal/api"
	"github.com/priyan-ssh/ai-journal/internal/datadir"
	"github.com/priyan-ssh/ai-journal/internal/media"
	"github.com/priyan-ssh/ai-journal/internal/vault"
	"github.com/priyan-ssh/ai-journal/web"
)

// serve runs the server until ctx is cancelled, then shuts down cleanly. ready,
// if not nil, is called with the listen address once requests can be served.
func serve(ctx context.Context, cfg config, log *slog.Logger, ready func(addr string)) error {
	if err := vault.CheckMemoryLock(); err != nil {
		return err
	}
	dir, err := datadir.Open(cfg.dataDir)
	if err != nil {
		return err
	}
	defer dir.Close()

	// The vault looks at the files and opens a plain journal, if that is what
	// is there. It never creates one: the first run waits for the owner's choice.
	files := media.NewFiles(dir.Path())
	vlt, err := vault.New(ctx, dir.Path(), vault.Options{
		Logger: log, IdleTimeout: cfg.idleTimeout,
		AfterOpen: api.PhotoCleanup(files, log),
	})
	if err != nil {
		return err
	}

	// The address is fixed on purpose: the journal is never reachable from the network.
	ln, err := net.Listen("tcp4", fmt.Sprintf("127.0.0.1:%d", cfg.port))
	if err != nil {
		return errors.Join(err, vlt.Shutdown(context.Background()))
	}
	port := ln.Addr().(*net.TCPAddr).Port

	apiServer := api.New(api.Options{Port: port, UI: web.UI(), Logger: log, Vault: vlt, Files: files})
	hs := &http.Server{
		Handler:           apiServer.Handler(),
		ReadHeaderTimeout: 5 * time.Second,
		ReadTimeout:       30 * time.Second,
		WriteTimeout:      30 * time.Second,
		IdleTimeout:       60 * time.Second,
		MaxHeaderBytes:    16 << 10,
	}

	errc := make(chan error, 1)
	go func() { errc <- hs.Serve(ln) }()
	log.Info("listening", "addr", ln.Addr().String())
	if ready != nil {
		ready(ln.Addr().String())
	}

	var serveErr error
	select {
	case <-ctx.Done():
		log.Info("shutting down")
	case serveErr = <-errc:
	}

	shutdownCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	shutdownErr := hs.Shutdown(shutdownCtx)
	// Locks an encrypted journal cleanly: checkpoint, close, wipe the key.
	closeErr := vlt.Shutdown(shutdownCtx)
	if errors.Is(serveErr, http.ErrServerClosed) {
		serveErr = nil
	}
	return errors.Join(serveErr, shutdownErr, closeErr)
}
