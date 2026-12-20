package api

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"
	"testing/fstest"
	"time"

	"github.com/priyan-ssh/ai-journal/internal/media"
	"github.com/priyan-ssh/ai-journal/internal/store"
	"github.com/priyan-ssh/ai-journal/internal/vault"
)

const (
	port   = 47421
	marker = "zebrafish-lighthouse"
	host   = "127.0.0.1:47421"
	idOne  = "01930000-0000-7000-8000-000000000001"
	jsonCT = "application/json"
	origin = "http://127.0.0.1:47421"
)

// fastKDF is the weakest Argon2id setting the vault accepts, to keep tests quick.
var fastKDF = &vault.KDFParams{MemoryKiB: 64 * 1024, Iterations: 1, Parallelism: 2}

type env struct {
	srv  *Server
	logs *bytes.Buffer
	dir  string
	vlt  *vault.Manager
}

func newEnv(t *testing.T, withStore bool) *env {
	t.Helper()
	logs := &bytes.Buffer{}
	ui := fstest.MapFS{
		"index.html":      {Data: []byte("<!doctype html><title>shell</title>")},
		"assets/app-1.js": {Data: []byte("console.log(1)")},
		"favicon.svg":     {Data: []byte("<svg/>")},
	}
	log := slog.New(slog.NewTextHandler(logs, &slog.HandlerOptions{Level: slog.LevelDebug}))
	// A fresh data folder needs setup; the vault never creates a journal by itself.
	dir := t.TempDir()
	files := media.NewFiles(dir)
	vlt, err := vault.New(t.Context(), dir, vault.Options{Logger: log, KDF: fastKDF, CheckEvery: time.Hour, AfterOpen: PhotoCleanup(files, log)})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { vlt.Shutdown(context.Background()) })
	if withStore {
		if err := vlt.SetupPlain(t.Context()); err != nil {
			t.Fatal(err)
		}
	} else {
		// A journal that is locked: encrypted at setup, then locked again.
		p, err := vlt.Begin(false, []byte("correct horse battery staple"))
		if err != nil {
			t.Fatal(err)
		}
		parts := strings.Split(string(p.RecoveryKey), "-")
		groups := [][]byte{[]byte(parts[p.ConfirmGroups[0]-1]), []byte(parts[p.ConfirmGroups[1]-1])}
		if _, err := vlt.Confirm(t.Context(), false, p.Token, groups); err != nil {
			t.Fatal(err)
		}
		if err := vlt.Lock(t.Context()); err != nil {
			t.Fatal(err)
		}
	}
	srv := New(Options{Port: port, UI: ui, Logger: log, Vault: vlt, Files: files})
	return &env{srv: srv, logs: logs, dir: dir, vlt: vlt}
}

type req struct {
	method, path, body string
	header             map[string]string
	noHost             bool
}

// do sends a request that looks like one from the app itself, then applies the
// overrides in r.
func (e *env) do(r req) *httptest.ResponseRecorder {
	var body io.Reader
	if r.body != "" {
		body = strings.NewReader(r.body)
	}
	hr := httptest.NewRequest(r.method, r.path, body)
	hr.Host = host
	if r.method != "GET" && r.method != "HEAD" {
		hr.Header.Set(RequestHeader, RequestHeaderValue)
		if r.method != "DELETE" {
			hr.Header.Set("Content-Type", jsonCT)
		}
	}
	for k, v := range r.header {
		if v == "" {
			hr.Header.Del(k)
		} else {
			hr.Header.Set(k, v)
		}
	}
	w := httptest.NewRecorder()
	e.srv.Handler().ServeHTTP(w, hr)
	return w
}

func (e *env) post(body string) *httptest.ResponseRecorder {
	return e.do(req{method: "POST", path: "/api/entries", body: body})
}

func errCode(t *testing.T, w *httptest.ResponseRecorder) string {
	t.Helper()
	var b errorBody
	if err := json.Unmarshal(w.Body.Bytes(), &b); err != nil {
		t.Fatalf("not a JSON error: %q", w.Body.String())
	}
	if ct := w.Header().Get("Content-Type"); !strings.HasPrefix(ct, jsonCT) {
		t.Errorf("error Content-Type = %q", ct)
	}
	return b.Error.Code
}

func decode[T any](t *testing.T, w *httptest.ResponseRecorder) T {
	t.Helper()
	var v T
	if err := json.Unmarshal(w.Body.Bytes(), &v); err != nil {
		t.Fatalf("bad JSON %q: %v", w.Body.String(), err)
	}
	return v
}

func TestForeignHostRefused(t *testing.T) {
	e := newEnv(t, true)
	for _, h := range []string{
		"evil.example", "evil.example:47421", "127.0.0.1", "127.0.0.1:80", "127.0.0.1:47422",
		"127.0.0.1.evil.example:47421", "localhost.evil.example:47421", "[::1]:47421", "0.0.0.0:47421", "",
	} {
		for _, path := range []string{"/api/health", "/api/entries", "/"} {
			r := httptest.NewRequest("GET", path, nil)
			r.Host = h
			w := httptest.NewRecorder()
			e.srv.Handler().ServeHTTP(w, r)
			if w.Code != http.StatusForbidden {
				t.Errorf("Host %q %s: status %d, want 403", h, path, w.Code)
			} else if got := errCode(t, w); got != codeBadHost {
				t.Errorf("Host %q: code %q", h, got)
			}
		}
	}
	for _, h := range []string{"127.0.0.1:47421", "localhost:47421", "LOCALHOST:47421"} {
		r := httptest.NewRequest("GET", "/api/health", nil)
		r.Host = h
		w := httptest.NewRecorder()
		e.srv.Handler().ServeHTTP(w, r)
		if w.Code != 200 {
			t.Errorf("Host %q: status %d, want 200", h, w.Code)
		}
	}
}

func TestForeignOriginRefused(t *testing.T) {
	e := newEnv(t, true)
	for _, o := range []string{
		"https://evil.example", "http://evil.example:47421", "null", "http://127.0.0.1", "https://127.0.0.1:47421",
		"http://127.0.0.1:47421.evil.example", "http://localhost:3000",
	} {
		for _, r := range []req{
			{method: "GET", path: "/api/entries"},
			{method: "POST", path: "/api/entries", body: `{"content":"x"}`},
			{method: "DELETE", path: "/api/entries/" + idOne},
		} {
			r.header = map[string]string{"Origin": o}
			w := e.do(r)
			if w.Code != http.StatusForbidden || errCode(t, w) != codeBadOrigin {
				t.Errorf("Origin %q %s: status %d", o, r.method, w.Code)
			}
		}
	}
	for _, o := range []string{origin, "http://localhost:47421"} {
		w := e.do(req{method: "POST", path: "/api/entries", body: `{"content":"x"}`, header: map[string]string{"Origin": o}})
		if w.Code != http.StatusCreated {
			t.Errorf("Origin %q: status %d, want 201", o, w.Code)
		}
	}
}

func TestCrossSiteFetchRefused(t *testing.T) {
	e := newEnv(t, true)
	for _, v := range []string{"cross-site", "same-site", "bogus"} {
		w := e.do(req{method: "GET", path: "/api/entries", header: map[string]string{"Sec-Fetch-Site": v}})
		if w.Code != http.StatusForbidden || errCode(t, w) != codeCrossSite {
			t.Errorf("Sec-Fetch-Site %q: status %d", v, w.Code)
		}
	}
	for _, v := range []string{"same-origin", "none"} {
		if w := e.do(req{method: "GET", path: "/api/entries", header: map[string]string{"Sec-Fetch-Site": v}}); w.Code != 200 {
			t.Errorf("Sec-Fetch-Site %q: status %d, want 200", v, w.Code)
		}
	}
}

func TestWritesNeedCustomHeaderAndJSON(t *testing.T) {
	e := newEnv(t, true)
	created := decode[store.Entry](t, e.post(`{"content":"x"}`))

	for _, r := range []req{
		{method: "POST", path: "/api/entries", body: `{"content":"x"}`},
		{method: "PUT", path: "/api/entries/" + created.ID, body: `{}`},
		{method: "DELETE", path: "/api/entries/" + created.ID},
	} {
		r.header = map[string]string{RequestHeader: ""}
		w := e.do(r)
		if w.Code != http.StatusForbidden || errCode(t, w) != codeMissingHeader {
			t.Errorf("%s without header: status %d", r.method, w.Code)
		}
		r.header = map[string]string{RequestHeader: "0"}
		if w := e.do(r); w.Code != http.StatusForbidden {
			t.Errorf("%s with wrong header value: status %d", r.method, w.Code)
		}
	}
	if w := e.do(req{method: "GET", path: "/api/entries/" + created.ID}); w.Code != 200 {
		t.Errorf("entry was deleted by a request that should have been refused: %d", w.Code)
	}

	for _, ct := range []string{"text/plain", "application/x-www-form-urlencoded", "multipart/form-data", ""} {
		w := e.do(req{method: "POST", path: "/api/entries", body: `{"content":"x"}`, header: map[string]string{"Content-Type": ct}})
		if w.Code != http.StatusUnsupportedMediaType || errCode(t, w) != codeUnsupportedType {
			t.Errorf("Content-Type %q: status %d", ct, w.Code)
		}
	}
	w := e.do(req{method: "POST", path: "/api/entries", body: `{"content":"x"}`, header: map[string]string{"Content-Type": "application/json; charset=utf-8"}})
	if w.Code != http.StatusCreated {
		t.Errorf("json with charset: status %d", w.Code)
	}

	// Reads need neither.
	if w := e.do(req{method: "GET", path: "/api/entries"}); w.Code != 200 {
		t.Errorf("GET: %d", w.Code)
	}
}

func TestNoCORSAndOptionsRefused(t *testing.T) {
	e := newEnv(t, true)
	for _, r := range []req{
		{method: "GET", path: "/api/health", header: map[string]string{"Origin": origin}},
		{method: "GET", path: "/api/health"},
		{method: "OPTIONS", path: "/api/entries", header: map[string]string{
			"Origin": "https://evil.example", "Access-Control-Request-Method": "POST"}},
		{method: "OPTIONS", path: "/api/entries", header: map[string]string{"Origin": origin}},
		{method: "GET", path: "/"},
		{method: "GET", path: "/nope"},
	} {
		w := e.do(r)
		for k := range w.Header() {
			if strings.HasPrefix(strings.ToLower(k), "access-control-") {
				t.Errorf("%s %s: response has %s", r.method, r.path, k)
			}
		}
		if r.method == "OPTIONS" && w.Code < 400 {
			t.Errorf("OPTIONS: status %d, want a refusal", w.Code)
		}
	}
}

func TestBodyLimit(t *testing.T) {
	e := newEnv(t, true)
	big := `{"content":"` + strings.Repeat("a", maxBodyBytes) + `"}`
	w := e.post(big)
	if w.Code != http.StatusRequestEntityTooLarge || errCode(t, w) != codeTooLarge {
		t.Errorf("status %d", w.Code)
	}
}

func TestBadBodies(t *testing.T) {
	e := newEnv(t, true)
	for name, body := range map[string]string{
		"not json":      `{"content":`,
		"unknown field": `{"content":"x","admin":true}`,
		"trailing data": `{"content":"x"} {"content":"y"}`,
		"wrong type":    `{"content":5}`,
		"empty":         ``,
		"bad id":        `{"content":"x","id":"nope"}`,
		"bad date":      `{"content":"x","entry_date":"tomorrow"}`,
	} {
		w := e.post(body)
		if w.Code != http.StatusBadRequest || errCode(t, w) != codeInvalid {
			t.Errorf("%s: status %d", name, w.Code)
		}
	}
}

func TestHealthAndLocked(t *testing.T) {
	e := newEnv(t, false)
	w := e.do(req{method: "GET", path: "/api/health"})
	if got := decode[map[string]any](t, w); w.Code != 200 || got["status"] != "ok" || got["locked"] != true {
		t.Errorf("locked health: %d %v", w.Code, got)
	}
	for _, r := range []req{
		{method: "GET", path: "/api/entries"},
		{method: "POST", path: "/api/entries", body: `{"content":"x"}`},
	} {
		w := e.do(r)
		if w.Code != http.StatusLocked || errCode(t, w) != codeLocked {
			t.Errorf("%s while locked: status %d", r.method, w.Code)
		}
	}
	// The UI still loads, so it can show a lock screen.
	if w := e.do(req{method: "GET", path: "/"}); w.Code != 200 {
		t.Errorf("UI while locked: %d", w.Code)
	}

	e = newEnv(t, true)
	if got := decode[map[string]any](t, e.do(req{method: "GET", path: "/api/health"})); got["locked"] != false {
		t.Errorf("unlocked health: %v", got)
	}
}

func TestEntryLifecycle(t *testing.T) {
	e := newEnv(t, true)

	w := e.post(`{"id":"` + idOne + `","title":"T","content":"first","entry_date":"2026-12-19","tz_offset_min":330}`)
	if w.Code != http.StatusCreated {
		t.Fatalf("create: %d %s", w.Code, w.Body)
	}
	first := decode[store.Entry](t, w)
	if first.ID != idOne || first.Title != "T" || first.TZOffsetMin == nil || *first.TZOffsetMin != 330 {
		t.Errorf("created: %+v", first)
	}

	// The same id again: saved once, the first version untouched.
	w = e.post(`{"id":"` + idOne + `","title":"other","content":"second","entry_date":"2026-12-01"}`)
	if w.Code != http.StatusOK {
		t.Errorf("duplicate create: status %d, want 200", w.Code)
	}
	if got := decode[store.Entry](t, w); !reflect.DeepEqual(got, first) {
		t.Errorf("duplicate returned %+v, want %+v", got, first)
	}
	list := decode[struct {
		Entries    []store.Summary `json:"entries"`
		NextCursor *string         `json:"next_cursor"`
	}](t, e.do(req{method: "GET", path: "/api/entries"}))
	if len(list.Entries) != 1 || list.NextCursor != nil || list.Entries[0].Snippet != "first" {
		t.Errorf("list: %+v", list)
	}

	got := decode[store.Entry](t, e.do(req{method: "GET", path: "/api/entries/" + idOne}))
	if !reflect.DeepEqual(got, first) {
		t.Errorf("get: %+v", got)
	}

	// Update, then a stale update.
	upd := `{"title":"T2","content":"edited","entry_date":"2026-12-19","expected_updated_at":"` + first.UpdatedAt + `"}`
	w = e.do(req{method: "PUT", path: "/api/entries/" + idOne, body: upd})
	if w.Code != 200 {
		t.Fatalf("update: %d %s", w.Code, w.Body)
	}
	second := decode[store.Entry](t, w)
	if second.Content != "edited" || second.UpdatedAt == first.UpdatedAt || second.CreatedAt != first.CreatedAt {
		t.Errorf("updated: %+v", second)
	}
	w = e.do(req{method: "PUT", path: "/api/entries/" + idOne, body: upd})
	if w.Code != http.StatusConflict || errCode(t, w) != codeConflict {
		t.Errorf("stale update: status %d", w.Code)
	}

	if w := e.do(req{method: "DELETE", path: "/api/entries/" + idOne}); w.Code != http.StatusNoContent {
		t.Errorf("delete: %d", w.Code)
	}
	for _, r := range []req{
		{method: "GET", path: "/api/entries/" + idOne},
		{method: "DELETE", path: "/api/entries/" + idOne},
		{method: "PUT", path: "/api/entries/" + idOne, body: upd},
	} {
		if w := e.do(r); w.Code != http.StatusNotFound || errCode(t, w) != codeNotFound {
			t.Errorf("%s after delete: %d", r.method, w.Code)
		}
	}
}

func TestListPagingOverHTTP(t *testing.T) {
	e := newEnv(t, true)
	for i := 0; i < 5; i++ {
		e.post(`{"content":"x","entry_date":"2026-12-1` + string(rune('0'+i)) + `"}`)
	}
	var dates []string
	path := "/api/entries?limit=2"
	for pages := 0; pages < 10; pages++ {
		page := decode[struct {
			Entries    []store.Summary `json:"entries"`
			NextCursor *string         `json:"next_cursor"`
		}](t, e.do(req{method: "GET", path: path}))
		for _, s := range page.Entries {
			dates = append(dates, s.EntryDate)
		}
		if page.NextCursor == nil {
			break
		}
		path = "/api/entries?limit=2&cursor=" + *page.NextCursor
	}
	if strings.Join(dates, ",") != "2026-12-14,2026-12-13,2026-12-12,2026-12-11,2026-12-10" {
		t.Errorf("dates = %v", dates)
	}
	for _, p := range []string{"/api/entries?limit=0", "/api/entries?limit=x", "/api/entries?cursor=junk"} {
		if w := e.do(req{method: "GET", path: p}); w.Code != http.StatusBadRequest {
			t.Errorf("%s: %d", p, w.Code)
		}
	}
}

func TestAPIResponsesAreNoStore(t *testing.T) {
	e := newEnv(t, true)
	for _, r := range []req{
		{method: "GET", path: "/api/health"},
		{method: "GET", path: "/api/entries"},
		{method: "GET", path: "/api/entries/" + idOne}, // 404
		{method: "GET", path: "/api/unknown"},
		{method: "POST", path: "/api/entries", body: `{"content":"x"}`},
		{method: "POST", path: "/api/entries", body: `{`},
		{method: "POST", path: "/api/entries", body: `{}`, header: map[string]string{RequestHeader: ""}},
		{method: "GET", path: "/api/health", header: map[string]string{"Origin": "https://evil.example"}},
	} {
		w := e.do(r)
		if got := w.Header().Get("Cache-Control"); got != "no-store" {
			t.Errorf("%s %s (%d): Cache-Control = %q", r.method, r.path, w.Code, got)
		}
		if w.Header().Get("X-Content-Type-Options") != "nosniff" {
			t.Errorf("%s %s: missing nosniff", r.method, r.path)
		}
	}
}

func TestUI(t *testing.T) {
	e := newEnv(t, true)

	w := e.do(req{method: "GET", path: "/"})
	if w.Code != 200 || !strings.Contains(w.Body.String(), "shell") {
		t.Fatalf("/: %d %q", w.Code, w.Body)
	}
	csp := w.Header().Get("Content-Security-Policy")
	for _, want := range []string{"default-src 'none'", "script-src 'self'", "frame-ancestors 'none'", "connect-src 'self'"} {
		if !strings.Contains(csp, want) {
			t.Errorf("CSP lacks %q: %s", want, csp)
		}
	}
	if strings.Contains(csp, "unsafe") || strings.Contains(csp, "http") {
		t.Errorf("CSP is too loose: %s", csp)
	}
	if w.Header().Get("X-Content-Type-Options") != "nosniff" || w.Header().Get("Cache-Control") == "" {
		t.Errorf("headers: %v", w.Header())
	}

	// A client-side route gets the shell.
	if w := e.do(req{method: "GET", path: "/entries/42"}); w.Code != 200 || !strings.Contains(w.Body.String(), "shell") {
		t.Errorf("SPA fallback: %d %q", w.Code, w.Body)
	}
	// Assets are served as themselves, cacheable.
	w = e.do(req{method: "GET", path: "/assets/app-1.js"})
	if w.Code != 200 || w.Body.String() != "console.log(1)" || !strings.Contains(w.Header().Get("Cache-Control"), "immutable") {
		t.Errorf("asset: %d %q %v", w.Code, w.Body, w.Header())
	}
	// A missing asset is a 404, not HTML.
	if w := e.do(req{method: "GET", path: "/assets/missing.js"}); w.Code != 404 || strings.Contains(w.Body.String(), "shell") {
		t.Errorf("missing asset: %d %q", w.Code, w.Body)
	}
	// Unknown API paths are JSON 404s, never the shell.
	for _, p := range []string{"/api/nope", "/api/", "/api/entries/a/b", "/api"} {
		w := e.do(req{method: "GET", path: p})
		if w.Code == 200 || strings.Contains(w.Body.String(), "shell") {
			t.Errorf("%s: %d %q", p, w.Code, w.Body)
		}
	}
	w = e.do(req{method: "GET", path: "/api/nope"})
	if w.Code != 404 || errCode(t, w) != codeNotFound {
		t.Errorf("unknown API path: %d", w.Code)
	}
	// Writes to UI paths are refused.
	if w := e.do(req{method: "POST", path: "/", body: `{}`}); w.Code != http.StatusMethodNotAllowed {
		t.Errorf("POST /: %d", w.Code)
	}
}

func TestPanicIsRecoveredWithoutLeakingContent(t *testing.T) {
	e := newEnv(t, true)
	h := e.srv.logRequests(e.srv.recoverPanics(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {
		panic("journal text: " + marker)
	})))
	r := httptest.NewRequest("GET", "/api/entries?q="+marker, nil)
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)

	if w.Code != 500 || errCode(t, w) != codeInternal {
		t.Errorf("status %d %q", w.Code, w.Body)
	}
	if strings.Contains(w.Body.String(), marker) || strings.Contains(e.logs.String(), marker) {
		t.Errorf("panic value leaked.\nbody: %s\nlogs: %s", w.Body, e.logs)
	}
	if !strings.Contains(e.logs.String(), "panic in handler") || !strings.Contains(e.logs.String(), "string") {
		t.Errorf("panic not logged: %s", e.logs)
	}
}

func TestNoJournalTextInLogs(t *testing.T) {
	e := newEnv(t, true)
	secretTitle := marker + "-title"
	w := e.post(`{"title":"` + secretTitle + `","content":"` + marker + ` body"}`)
	id := decode[store.Entry](t, w).ID
	e.do(req{method: "GET", path: "/api/entries?cursor=" + marker})
	e.do(req{method: "GET", path: "/api/entries?q=" + marker})
	e.do(req{method: "GET", path: "/api/entries/" + id})
	e.do(req{method: "PUT", path: "/api/entries/" + id, body: `{"content":"` + marker + `", "bogus": 1}`})
	e.do(req{method: "POST", path: "/api/entries", body: `{"content":"` + marker})
	e.do(req{method: "DELETE", path: "/api/entries/" + id})

	logs := e.logs.String()
	if logs == "" {
		t.Fatal("no logs at all; the test is not testing anything")
	}
	for _, leak := range []string{marker, id, "cursor=", "?"} {
		if strings.Contains(logs, leak) {
			t.Errorf("logs contain %q:\n%s", leak, logs)
		}
	}
	if !strings.Contains(logs, "POST /api/entries") || !strings.Contains(logs, "status=201") {
		t.Errorf("request log is missing the route or status:\n%s", logs)
	}
}

func TestStoreFailureIsLoggedWithoutContent(t *testing.T) {
	e := newEnv(t, true)
	_, st, release, err := e.srv.vault.Acquire(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer release()
	if err := st.Close(); err != nil {
		t.Fatal(err)
	}
	w := e.post(`{"title":"` + marker + `","content":"` + marker + `"}`)
	if w.Code != http.StatusInternalServerError || errCode(t, w) != codeInternal {
		t.Fatalf("status = %d, want a 500 with code %q", w.Code, codeInternal)
	}
	if !strings.Contains(e.logs.String(), "store error") {
		t.Error("the failure was not logged")
	}
	if strings.Contains(e.logs.String(), marker) {
		t.Error("journal text in the log")
	}
}
