package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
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
	return startWith(t, config{dataDir: dataDir})
}

func startWith(t *testing.T, cfg config) (addr string, logs *bytes.Buffer, stop func() error) {
	t.Helper()
	ctx, cancel := context.WithCancel(t.Context())
	logs = &bytes.Buffer{}
	log := slog.New(slog.NewTextHandler(logs, nil))
	readyc := make(chan string, 1)
	done := make(chan error, 1)
	go func() {
		done <- serve(ctx, cfg, log, func(a string) { readyc <- a })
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

// setupPlain does the first-run choice of a journal without encryption.
func setupPlain(t *testing.T, addr string) {
	t.Helper()
	if code, body := request(t, "POST", "http://"+addr+"/api/vault/setup", `{"mode":"plain"}`); code != 200 {
		t.Fatalf("setup: %d %s", code, body)
	}
}

func TestServeEndToEnd(t *testing.T) {
	dataDir := filepath.Join(t.TempDir(), "data")
	addr, logs, stop := start(t, dataDir)
	// A first run waits for the owner's choice and creates no database.
	if _, err := os.Stat(filepath.Join(dataDir, "journal.db")); err == nil {
		t.Fatal("journal.db created without setup")
	}
	if code, _ := request(t, "POST", "http://"+addr+"/api/entries", `{"content":"x"}`); code != http.StatusLocked {
		t.Fatalf("entries before setup: %d, want 423", code)
	}
	setupPlain(t, addr)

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
	setupPlain(t, addr)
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

// The whole encrypted life of a journal through the real server: setup, use,
// lock, restart (which comes up locked), unlock, and a clean SIGTERM-style stop.
func TestEncryptedJournalEndToEnd(t *testing.T) {
	dataDir := t.TempDir()
	pass := "correct horse battery staple"
	addr, logs, stop := start(t, dataDir)
	base := "http://" + addr

	code, body := request(t, "POST", base+"/api/vault/setup", `{"mode":"begin","passphrase":"`+pass+`"}`)
	if code != 200 {
		t.Fatalf("begin: %d %s", code, body)
	}
	var b struct {
		Token       string `json:"token"`
		RecoveryKey string `json:"recovery_key"`
		Groups      [2]int `json:"confirm_groups"`
	}
	if err := json.Unmarshal([]byte(body), &b); err != nil {
		t.Fatal(err)
	}
	parts := strings.Split(b.RecoveryKey, "-")
	confirm := fmt.Sprintf(`{"mode":"confirm","token":"%s","groups":["%s","%s"]}`, b.Token, parts[b.Groups[0]-1], parts[b.Groups[1]-1])
	if code, body := request(t, "POST", base+"/api/vault/setup", confirm); code != 200 {
		t.Fatalf("confirm: %d %s", code, body)
	}
	if code, _ := request(t, "POST", base+"/api/entries", `{"title":"`+marker+`","content":"`+marker+` body"}`); code != 201 {
		t.Fatalf("create: %d", code)
	}
	if code, _ := request(t, "POST", base+"/api/vault/lock", ``); code != 200 {
		t.Fatalf("lock: %d", code)
	}
	if code, _ := request(t, "GET", base+"/api/entries", ""); code != http.StatusLocked {
		t.Fatalf("entries while locked: %d", code)
	}
	if code, _ := request(t, "POST", base+"/api/vault/unlock", `{"passphrase":"`+pass+`"}`); code != 200 {
		t.Fatalf("unlock: %d", code)
	}
	if err := stop(); err != nil { // the same path SIGTERM takes
		t.Fatalf("shutdown: %v", err)
	}
	if wal, err := os.Stat(filepath.Join(dataDir, "journal.db-wal")); err == nil && wal.Size() != 0 {
		t.Errorf("WAL has %d bytes after a clean shutdown", wal.Size())
	}
	for _, secret := range []string{pass, b.RecoveryKey, marker} {
		if strings.Contains(logs.String(), secret) {
			t.Errorf("logs contain a secret or journal text")
		}
	}
	entries, _ := os.ReadDir(dataDir)
	for _, e := range entries {
		data, _ := os.ReadFile(filepath.Join(dataDir, e.Name()))
		if bytes.Contains(data, []byte(marker)) || bytes.HasPrefix(data, []byte("SQLite format 3")) {
			t.Errorf("%s is readable", e.Name())
		}
	}

	// A restart comes up locked, and unlocking shows the entry.
	addr, _, _ = start(t, dataDir)
	base = "http://" + addr
	if code, body := request(t, "GET", base+"/api/vault/status", ""); code != 200 || !strings.Contains(body, `"locked"`) {
		t.Fatalf("status after restart: %d %s", code, body)
	}
	if code, _ := request(t, "GET", base+"/api/entries", ""); code != http.StatusLocked {
		t.Errorf("entries after restart: %d", code)
	}
	if code, _ := request(t, "POST", base+"/api/vault/unlock", `{"passphrase":"`+pass+`"}`); code != 200 {
		t.Fatalf("unlock: %d", code)
	}
	if code, body := request(t, "GET", base+"/api/entries", ""); code != 200 || !strings.Contains(body, marker) {
		t.Errorf("entries after unlock: %d %s", code, body)
	}
}

// The idle timer runs on the real clock in the server.
func TestIdleTimeoutInServer(t *testing.T) {
	addr, _, _ := startWith(t, config{dataDir: t.TempDir(), idleTimeout: 300 * time.Millisecond})
	base := "http://" + addr
	pass := "correct horse battery staple"
	_, body := request(t, "POST", base+"/api/vault/setup", `{"mode":"begin","passphrase":"`+pass+`"}`)
	var b struct {
		Token       string `json:"token"`
		RecoveryKey string `json:"recovery_key"`
		Groups      [2]int `json:"confirm_groups"`
	}
	json.Unmarshal([]byte(body), &b)
	parts := strings.Split(b.RecoveryKey, "-")
	request(t, "POST", base+"/api/vault/setup", fmt.Sprintf(`{"mode":"confirm","token":"%s","groups":["%s","%s"]}`, b.Token, parts[b.Groups[0]-1], parts[b.Groups[1]-1]))
	if code, _ := request(t, "GET", base+"/api/entries", ""); code != 200 {
		t.Fatalf("right after setup: %d", code)
	}
	time.Sleep(500 * time.Millisecond)
	if code, _ := request(t, "GET", base+"/api/entries", ""); code != http.StatusLocked {
		t.Errorf("after the idle timeout: %d", code)
	}
}
