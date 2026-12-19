package main

import (
	"bytes"
	"context"
	"errors"
	"io"
	"log/slog"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/priyan-ssh/ai-journal/internal/datadir"
)

const marker = "zebrafish-lighthouse"

// start runs serve on a free port and returns its address and a stop function
// that waits for a clean exit.
func start(t *testing.T, dataDir string) (addr string, logs *bytes.Buffer, stop func() error) {
	t.Helper()
	ctx, cancel := context.WithCancel(t.Context())
	logs = &bytes.Buffer{}
	log := slog.New(slog.NewTextHandler(logs, nil))
	readyc := make(chan string, 1)
	done := make(chan error, 1)
	go func() {
		done <- serve(ctx, config{dataDir: dataDir}, log, func(a string) { readyc <- a })
	}()
	select {
	case addr = <-readyc:
	case err := <-done:
		cancel()
		t.Fatalf("serve returned early: %v", err)
	case <-time.After(30 * time.Second):
		cancel()
		t.Fatal("serve did not become ready")
	}
	stopped := false
	stop = func() error {
		stopped = true
		cancel()
		select {
		case err := <-done:
			return err
		case <-time.After(30 * time.Second):
			return errors.New("serve did not stop")
		}
	}
	t.Cleanup(func() {
		if !stopped {
			stop()
		}
	})
	return addr, logs, stop
}

func request(t *testing.T, method, url, body string) (int, string) {
	t.Helper()
	req, err := http.NewRequest(method, url, strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	if method != "GET" {
		req.Header.Set("X-AI-Journal", "1")
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, string(b)
}

func TestServeEndToEnd(t *testing.T) {
	dataDir := filepath.Join(t.TempDir(), "data")
	addr, logs, stop := start(t, dataDir)

	if !strings.HasPrefix(addr, "127.0.0.1:") {
		t.Fatalf("listening on %q, want loopback only", addr)
	}
	if code, body := request(t, "GET", "http://"+addr+"/api/health", ""); code != 200 || !strings.Contains(body, `"ok"`) {
		t.Errorf("health: %d %s", code, body)
	}
	if code, body := request(t, "GET", "http://"+addr+"/", ""); code != 200 || !strings.Contains(body, "<html") {
		t.Errorf("UI: %d %s", code, body)
	}
	code, _ := request(t, "POST", "http://"+addr+"/api/entries", `{"title":"`+marker+`","content":"`+marker+`"}`)
	if code != http.StatusCreated {
		t.Fatalf("create: %d", code)
	}
	if code, _ := request(t, "GET", "http://"+addr+"/api/entries?cursor="+marker, ""); code != 400 {
		t.Errorf("bad cursor: %d", code)
	}

	// Files and directories are private, including the WAL files that exist now.
	want := map[string]os.FileMode{
		"":                0o700,
		"ai-journal.lock": 0o600,
		"journal.db":      0o600,
		"journal.db-wal":  0o600,
		"journal.db-shm":  0o600,
	}
	for name, mode := range want {
		info, err := os.Stat(filepath.Join(dataDir, name))
		if err != nil {
			t.Errorf("%q: %v", name, err)
		} else if info.Mode().Perm() != mode {
			t.Errorf("%q mode = %o, want %o", name, info.Mode().Perm(), mode)
		}
	}

	if err := stop(); err != nil {
		t.Errorf("shutdown: %v", err)
	}
	if strings.Contains(logs.String(), marker) {
		t.Errorf("journal text in logs:\n%s", logs)
	}
	if _, err := net.DialTimeout("tcp", addr, time.Second); err == nil {
		t.Error("still listening after shutdown")
	}
	// Shutdown released the lock and left a checkpointed database behind.
	if wal, err := os.Stat(filepath.Join(dataDir, "journal.db-wal")); err == nil && wal.Size() != 0 {
		t.Errorf("WAL has %d bytes after a clean shutdown", wal.Size())
	}
	d, err := datadir.Open(dataDir)
	if err != nil {
		t.Fatalf("data dir still locked after shutdown: %v", err)
	}
	d.Close()
}

func TestDataPersistsAcrossRestart(t *testing.T) {
	dataDir := t.TempDir()
	addr, _, stop := start(t, dataDir)
	if code, _ := request(t, "POST", "http://"+addr+"/api/entries",
		`{"id":"01930000-0000-7000-8000-000000000001","content":"hello"}`); code != 201 {
		t.Fatalf("create: %d", code)
	}
	if err := stop(); err != nil {
		t.Fatal(err)
	}
	addr, _, _ = start(t, dataDir)
	if code, body := request(t, "GET", "http://"+addr+"/api/entries/01930000-0000-7000-8000-000000000001", ""); code != 200 || !strings.Contains(body, "hello") {
		t.Errorf("after restart: %d %s", code, body)
	}
}

func TestSecondInstanceRefused(t *testing.T) {
	dataDir := t.TempDir()
	start(t, dataDir)

	err := serve(t.Context(), config{dataDir: dataDir}, slog.New(slog.DiscardHandler), nil)
	if !errors.Is(err, datadir.ErrLocked) {
		t.Fatalf("second serve error = %v, want ErrLocked", err)
	}
	if !strings.Contains(err.Error(), dataDir) {
		t.Errorf("error should name the directory: %v", err)
	}
}

func TestPortInUseFailsCleanly(t *testing.T) {
	ln, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	port := ln.Addr().(*net.TCPAddr).Port

	dataDir := t.TempDir()
	err = serve(t.Context(), config{dataDir: dataDir, port: port}, slog.New(slog.DiscardHandler), nil)
	if err == nil {
		t.Fatal("expected an error")
	}
	// The lock was released.
	d, err := datadir.Open(dataDir)
	if err != nil {
		t.Fatalf("lock leaked: %v", err)
	}
	d.Close()
}

func TestConfigFromEnv(t *testing.T) {
	env := func(m map[string]string) func(string) string { return func(k string) string { return m[k] } }
	if c, err := configFromEnv(env(nil)); err != nil || c.dataDir != "./data" || c.port != defaultPort {
		t.Errorf("defaults: %+v %v", c, err)
	}
	if c, err := configFromEnv(env(map[string]string{"DATA_DIR": "/x", "AI_JOURNAL_PORT": "1234"})); err != nil || c.dataDir != "/x" || c.port != 1234 {
		t.Errorf("custom: %+v %v", c, err)
	}
	for _, bad := range []string{"0", "65536", "abc", "-1"} {
		if _, err := configFromEnv(env(map[string]string{"AI_JOURNAL_PORT": bad})); err == nil {
			t.Errorf("port %q accepted", bad)
		}
	}
}
