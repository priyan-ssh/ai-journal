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
	"github.com/priyan-ssh/ai-journal/internal/store"
	"github.com/priyan-ssh/ai-journal/web"
)

// serve runs the server until ctx is cancelled, then shuts down cleanly. ready,
// if not nil, is called with the listen address once requests can be served.
func serve(ctx context.Context, cfg config, log *slog.Logger, ready func(addr string)) error {
	dir, err := datadir.Open(cfg.dataDir)
	if err != nil {
		return err
	}
	defer dir.Close()

	st, err := store.Open(ctx, dir.Path(), nil)
	if err != nil {
		return err
	}

	// The address is fixed on purpose: the journal is never reachable from the network.
	ln, err := net.Listen("tcp4", fmt.Sprintf("127.0.0.1:%d", cfg.port))
	if err != nil {
		return errors.Join(err, st.Close())
	}
	port := ln.Addr().(*net.TCPAddr).Port

	apiServer := api.New(api.Options{Port: port, UI: web.UI(), Logger: log})
	apiServer.SetStore(st)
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
	apiServer.SetStore(nil)
	closeErr := st.Close()
	if errors.Is(serveErr, http.ErrServerClosed) {
		serveErr = nil
	}
	return errors.Join(serveErr, shutdownErr, closeErr)
}
