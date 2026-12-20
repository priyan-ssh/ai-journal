package api

import (
	"bytes"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync"
	"testing"
	"testing/fstest"
	"time"

	"github.com/priyan-ssh/ai-journal/internal/media"
	"github.com/priyan-ssh/ai-journal/internal/store"
	"github.com/priyan-ssh/ai-journal/internal/vault"
)

const (
	passA = "correct horse battery staple"
	passB = "another quiet purple umbrella"
)

type clock struct {
	mu sync.Mutex
	t  time.Time
}

func (c *clock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.t
}

func (c *clock) Advance(d time.Duration) {
	c.mu.Lock()
	c.t = c.t.Add(d)
	c.mu.Unlock()
}

func newClockEnv(t *testing.T, idle time.Duration) (*env, *clock) {
	t.Helper()
	c := &clock{t: time.Date(2026, 12, 19, 9, 0, 0, 0, time.UTC)}
	e := &env{logs: &bytes.Buffer{}}
	log := slog.New(slog.NewTextHandler(e.logs, &slog.HandlerOptions{Level: slog.LevelDebug}))
	e.dir = t.TempDir()
	files := media.NewFiles(e.dir)
	vlt, err := vault.New(t.Context(), e.dir, vault.Options{Logger: log, KDF: fastKDF, Now: c.Now, IdleTimeout: idle, CheckEvery: time.Hour, AfterOpen: PhotoCleanup(files, log)})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { vlt.Shutdown(t.Context()) })
	e.vlt = vlt
	e.srv = New(Options{Port: port, UI: fstest.MapFS{"index.html": {Data: []byte("x")}}, Logger: log, Vault: vlt, Files: files})
	return e, c
}

func (e *env) vault(method, path, body string) *httptest.ResponseRecorder {
	return e.do(req{method: method, path: "/api/vault/" + path, body: body})
}

type beginResp struct {
	Token         string `json:"token"`
	RecoveryKey   string `json:"recovery_key"`
	ConfirmGroups [2]int `json:"confirm_groups"`
	Expires       int    `json:"expires_in_seconds"`
}

// twoStep runs begin and confirm on /setup or /encrypt and returns the key.
func (e *env) twoStep(t *testing.T, endpoint, pass string) string {
	t.Helper()
	w := e.vault("POST", endpoint, `{"mode":"begin","passphrase":"`+pass+`"}`)
	if w.Code != 200 {
		t.Fatalf("begin: %d %s", w.Code, w.Body)
	}
	b := decode[beginResp](t, w)
	parts := strings.Split(b.RecoveryKey, "-")
	g := fmt.Sprintf(`["%s","%s"]`, strings.ToLower(parts[b.ConfirmGroups[0]-1]), parts[b.ConfirmGroups[1]-1])
	w = e.vault("POST", endpoint, `{"mode":"confirm","token":"`+b.Token+`","groups":`+g+`}`)
	if w.Code != 200 {
		t.Fatalf("confirm: %d %s", w.Code, w.Body)
	}
	return b.RecoveryKey
}

func state(t *testing.T, e *env) vault.Status {
	t.Helper()
	w := e.vault("GET", "status", "")
	if w.Code != 200 {
		t.Fatalf("status: %d %s", w.Code, w.Body)
	}
	return decode[vault.Status](t, w)
}

func TestVaultFlowOverHTTP(t *testing.T) {
	e, _ := newClockEnv(t, 0)
	if st := state(t, e); st.State != vault.StateNeedsSetup || st.MinChars != vault.MinPassphraseChars {
		t.Fatalf("status = %+v", st)
	}
	if w := e.do(req{method: "GET", path: "/api/entries"}); w.Code != http.StatusLocked || errCode(t, w) != codeNeedsSetup {
		t.Errorf("entries before setup: %d", w.Code)
	}

	// Short passphrase: a clear message, nothing started.
	w := e.vault("POST", "setup", `{"mode":"begin","passphrase":"short"}`)
	if w.Code != 400 || errCode(t, w) != codePassphraseShort || !strings.Contains(w.Body.String(), "12") {
		t.Errorf("short passphrase: %d %s", w.Code, w.Body)
	}

	// Begin changes nothing; a wrong retype is refused with the key still valid.
	w = e.vault("POST", "setup", `{"mode":"begin","passphrase":"`+passA+`"}`)
	b := decode[beginResp](t, w)
	if len(b.RecoveryKey) != 69 || b.Token == "" || b.Expires <= 0 {
		t.Fatalf("begin response: %+v", b)
	}
	if st := state(t, e); st.State != vault.StateNeedsSetup {
		t.Errorf("state after begin: %s", st.State)
	}
	w = e.vault("POST", "setup", `{"mode":"confirm","token":"`+b.Token+`","groups":["AAAA","BBBB"]}`)
	if w.Code != 400 || errCode(t, w) != codeConfirmMismatch {
		t.Errorf("wrong groups: %d %s", w.Code, w.Body)
	}
	parts := strings.Split(b.RecoveryKey, "-")
	g := fmt.Sprintf(`["%s","%s"]`, parts[b.ConfirmGroups[0]-1], parts[b.ConfirmGroups[1]-1])
	if w = e.vault("POST", "setup", `{"mode":"confirm","token":"`+b.Token+`","groups":`+g+`}`); w.Code != 200 {
		t.Fatalf("confirm: %d %s", w.Code, w.Body)
	}
	if st := state(t, e); st.State != vault.StateOpen || !st.Encrypted {
		t.Fatalf("after setup: %+v", st)
	}

	// Use the journal, lock it, and see 423 everywhere it matters.
	w = e.post(`{"title":"` + marker + `","content":"` + marker + ` ü"}`)
	if w.Code != 201 {
		t.Fatal(w.Code, w.Body)
	}
	id := decode[store.Entry](t, w).ID
	if w = e.vault("POST", "lock", ""); w.Code != 200 || state(t, e).State != vault.StateLocked {
		t.Fatalf("lock: %d %s", w.Code, w.Body)
	}
	for _, r := range []req{
		{method: "GET", path: "/api/entries"},
		{method: "GET", path: "/api/entries/" + id},
		{method: "POST", path: "/api/entries", body: `{"content":"x"}`},
		{method: "DELETE", path: "/api/entries/" + id},
	} {
		if w := e.do(r); w.Code != http.StatusLocked || errCode(t, w) != codeLocked {
			t.Errorf("%s %s while locked: %d", r.method, r.path, w.Code)
		}
	}
	if w := e.do(req{method: "GET", path: "/api/health"}); !strings.Contains(w.Body.String(), `"locked":true`) {
		t.Errorf("health: %s", w.Body)
	}

	// Wrong secrets: 401, same words, nothing echoed.
	for _, body := range []string{
		`{"passphrase":"` + passA + `x"}`,
		`{"recovery_key":"` + strings.ReplaceAll(b.RecoveryKey, b.RecoveryKey[:4], "7777") + `"}`,
	} {
		w := e.vault("POST", "unlock", body)
		if w.Code != 401 && w.Code != 400 {
			t.Errorf("wrong secret: %d %s", w.Code, w.Body)
		}
		if strings.Contains(w.Body.String(), passA) || strings.Contains(w.Body.String(), "7777") {
			t.Errorf("response echoes input: %s", w.Body)
		}
	}
	if w := e.vault("POST", "unlock", `{"recovery_key":"ABC"}`); w.Code != 400 || errCode(t, w) != codeBadRecoveryKey {
		t.Errorf("typo'd recovery key: %d %s", w.Code, w.Body)
	}
	// Both, or neither: a bad request, not a guess.
	for _, body := range []string{`{}`, `{"passphrase":"a","recovery_key":"b"}`, `{"nope":1}`, `{"passphrase":5}`, `[`} {
		if w := e.vault("POST", "unlock", body); w.Code != 400 {
			t.Errorf("unlock %s: %d", body, w.Code)
		}
	}

	// Right ones: the passphrase, then the recovery key typed loosely.
	if w := e.vault("POST", "unlock", `{"passphrase":"`+passA+`"}`); w.Code != 200 {
		t.Fatalf("unlock: %d %s", w.Code, w.Body)
	}
	if w := e.do(req{method: "GET", path: "/api/entries/" + id}); w.Code != 200 || !strings.Contains(w.Body.String(), marker) {
		t.Errorf("entry after unlock: %d", w.Code)
	}
	e.vault("POST", "lock", "")
	loose := strings.ToLower(strings.ReplaceAll(b.RecoveryKey, "-", " "))
	if w := e.vault("POST", "unlock", `{"recovery_key":"`+loose+`"}`); w.Code != 200 {
		t.Fatalf("unlock with recovery key: %d %s", w.Code, w.Body)
	}

	// Change the passphrase: the old one stops working, the key still does.
	w = e.vault("POST", "passphrase", `{"current_passphrase":"`+passA+`","new_passphrase":"`+passB+`"}`)
	if w.Code != 200 {
		t.Fatalf("change: %d %s", w.Code, w.Body)
	}
	e.vault("POST", "lock", "")
	if w := e.vault("POST", "unlock", `{"passphrase":"`+passA+`"}`); w.Code != 401 {
		t.Errorf("old passphrase: %d", w.Code)
	}
	if w := e.vault("POST", "unlock", `{"passphrase":"`+passB+`"}`); w.Code != 200 {
		t.Errorf("new passphrase: %d %s", w.Code, w.Body)
	}
	w = e.vault("POST", "passphrase", `{"recovery_key":"`+b.RecoveryKey+`","new_passphrase":"short"}`)
	if w.Code != 400 || errCode(t, w) != codePassphraseShort {
		t.Errorf("short new passphrase: %d %s", w.Code, w.Body)
	}

	// Nothing secret was logged.
	for _, leak := range []string{passA, passB, b.RecoveryKey, parts[0], marker} {
		if strings.Contains(e.logs.String(), leak) {
			t.Errorf("logs contain %q", leak)
		}
	}
}

func TestVaultResponsesAreGuarded(t *testing.T) {
	e, _ := newClockEnv(t, 0)
	e.twoStep(t, "setup", passA)
	for _, r := range []req{
		{method: "GET", path: "/api/vault/status"},
		{method: "POST", path: "/api/vault/unlock", body: `{"passphrase":"x"}`},
		{method: "POST", path: "/api/vault/setup", body: `{"mode":"begin","passphrase":"` + passA + `"}`},
		{method: "POST", path: "/api/vault/activity"},
	} {
		w := e.do(r)
		if cc := w.Header().Get("Cache-Control"); cc != "no-store" {
			t.Errorf("%s %s: Cache-Control %q", r.method, r.path, cc)
		}
	}
	for _, r := range []req{
		{method: "POST", path: "/api/vault/unlock", body: `{"passphrase":"` + passA + `"}`},
		{method: "POST", path: "/api/vault/lock"},
		{method: "POST", path: "/api/vault/activity"},
		{method: "POST", path: "/api/vault/passphrase", body: `{}`},
	} {
		r.header = map[string]string{RequestHeader: ""}
		if w := e.do(r); w.Code != 403 || errCode(t, w) != codeMissingHeader {
			t.Errorf("%s without header: %d", r.path, w.Code)
		}
		r.header = map[string]string{"Origin": "https://evil.example"}
		if w := e.do(r); w.Code != 403 || errCode(t, w) != codeBadOrigin {
			t.Errorf("%s from another origin: %d", r.path, w.Code)
		}
		r.header = map[string]string{"Sec-Fetch-Site": "cross-site"}
		if w := e.do(r); w.Code != 403 {
			t.Errorf("%s cross-site: %d", r.path, w.Code)
		}
		r.header = map[string]string{"Content-Type": "text/plain"}
		if r.body != "" {
			if w := e.do(r); w.Code != http.StatusUnsupportedMediaType {
				t.Errorf("%s as text/plain: %d", r.path, w.Code)
			}
		}
	}
	// GET status from another host is refused too.
	r := httptest.NewRequest("GET", "/api/vault/status", nil)
	r.Host = "evil.example"
	w := httptest.NewRecorder()
	e.srv.Handler().ServeHTTP(w, r)
	if w.Code != 403 {
		t.Errorf("foreign host: %d", w.Code)
	}
	if st := state(t, e); st.State != vault.StateOpen {
		t.Errorf("refused requests changed the state: %+v", st)
	}
}

// JSON escapes in a passphrase decode to the same text as typed characters.
func TestSecretDecoding(t *testing.T) {
	e, _ := newClockEnv(t, 0)
	pass := "caf\u00e9 \U0001F338 and \"quotes\" \\ slash / tab\t end"
	quoted, _ := json.Marshal(pass)
	esc := `caf\u00e9 \ud83c\udf38 and \"quotes\" \\ slash \/ tab\t end`
	e.vault("POST", "setup", `{"mode":"begin","passphrase":"`+esc+`"}`)
	w := e.vault("POST", "setup", `{"mode":"begin","passphrase":"`+esc+`"}`)
	b := decode[beginResp](t, w)
	parts := strings.Split(b.RecoveryKey, "-")
	g := fmt.Sprintf(`["%s","%s"]`, parts[b.ConfirmGroups[0]-1], parts[b.ConfirmGroups[1]-1])
	if w = e.vault("POST", "setup", `{"mode":"confirm","token":"`+b.Token+`","groups":`+g+`}`); w.Code != 200 {
		t.Fatalf("%d %s", w.Code, w.Body)
	}
	e.vault("POST", "lock", "")
	// The same text, typed directly and escaped differently, and decomposed.
	for _, body := range []string{
		`{"passphrase":` + string(quoted) + `}`,
		`{"passphrase":"cafe\u0301 🌸 and \"quotes\" \\ slash / tab\t end"}`,
	} {
		if w := e.vault("POST", "unlock", body); w.Code != 200 {
			t.Errorf("%s: %d %s", body, w.Code, w.Body)
		}
		e.vault("POST", "lock", "")
	}
	for _, bad := range []string{`"\ud83c"`, `"\udf38\ud83c"`, `"\x"`, `"\u12"`, `"abc\`} {
		if w := e.vault("POST", "unlock", `{"passphrase":`+bad+`}`); w.Code != 400 {
			t.Errorf("%s: %d", bad, w.Code)
		}
	}
	var s secret
	if err := s.UnmarshalJSON([]byte(`"a\u0000b"`)); err != nil || len(s) != 3 {
		t.Errorf("NUL: %v %q", err, s)
	}
}

func TestVaultThrottleOverHTTP(t *testing.T) {
	e, c := newClockEnv(t, 0)
	e.twoStep(t, "setup", passA)
	e.vault("POST", "lock", "")
	for range 4 {
		if w := e.vault("POST", "unlock", `{"passphrase":"wrong wrong wrong"}`); w.Code != 401 {
			t.Fatalf("%d", w.Code)
		}
	}
	w := e.vault("POST", "unlock", `{"passphrase":"`+passA+`"}`)
	if w.Code != 429 || errCode(t, w) != codeThrottled || w.Header().Get("Retry-After") == "" {
		t.Fatalf("throttle: %d %s %v", w.Code, w.Body, w.Header())
	}
	c.Advance(2 * time.Second)
	if w := e.vault("POST", "unlock", `{"passphrase":"`+passA+`"}`); w.Code != 200 {
		t.Errorf("after waiting: %d %s", w.Code, w.Body)
	}
}

// Activity: real use and the explicit signal extend the session; polling does not.
func TestIdleLockOverHTTP(t *testing.T) {
	e, c := newClockEnv(t, 15*time.Minute)
	e.twoStep(t, "setup", passA)

	c.Advance(10 * time.Minute)
	// Background polling of every kind.
	for range 3 {
		e.do(req{method: "GET", path: "/api/health"})
		e.vault("GET", "status", "")
		e.do(req{method: "GET", path: "/api/entries"})
	}
	c.Advance(6 * time.Minute) // 16 minutes since unlock, polls notwithstanding
	if w := e.do(req{method: "GET", path: "/api/entries"}); w.Code != http.StatusLocked {
		t.Fatalf("polling kept the session alive: %d", w.Code)
	}
	waitState(t, e, vault.StateLocked)

	e.vault("POST", "unlock", `{"passphrase":"`+passA+`"}`)
	c.Advance(10 * time.Minute)
	if w := e.vault("POST", "activity", ""); w.Code != http.StatusNoContent {
		t.Fatalf("activity: %d", w.Code)
	}
	c.Advance(10 * time.Minute)
	if w := e.do(req{method: "GET", path: "/api/entries"}); w.Code != 200 {
		t.Fatalf("explicit activity did not extend the session: %d", w.Code)
	}
	// A save is real use too.
	c.Advance(4 * time.Minute)
	if w := e.post(`{"content":"typed"}`); w.Code != 201 {
		t.Fatal(w.Code)
	}
	c.Advance(10 * time.Minute)
	if w := e.do(req{method: "GET", path: "/api/entries"}); w.Code != 200 {
		t.Fatalf("a save did not extend the session: %d", w.Code)
	}
}

func waitState(t *testing.T, e *env, want vault.State) {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for state(t, e).State != want {
		if time.Now().After(deadline) {
			t.Fatalf("state never became %s", want)
		}
		time.Sleep(5 * time.Millisecond)
	}
}

func TestEncryptExistingOverHTTP(t *testing.T) {
	e, _ := newClockEnv(t, 0)
	e.vault("POST", "setup", `{"mode":"plain"}`)
	for i := range 3 {
		if w := e.post(fmt.Sprintf(`{"title":"%s %d","content":"%s ü"}`, marker, i, marker)); w.Code != 201 {
			t.Fatal(w.Code)
		}
	}
	if w := e.vault("POST", "setup", `{"mode":"plain"}`); w.Code != 409 {
		t.Errorf("second setup: %d", w.Code)
	}
	if w := e.vault("POST", "lock", ""); w.Code != 409 || errCode(t, w) != codeWrongState {
		t.Errorf("lock on a plain journal: %d %s", w.Code, w.Body)
	}
	if st := state(t, e); st.State != vault.StateOpen || st.Encrypted {
		t.Fatalf("%+v", st)
	}
	// /setup's two steps are not for an existing journal.
	if w := e.vault("POST", "setup", `{"mode":"begin","passphrase":"`+passA+`"}`); w.Code != 409 {
		t.Errorf("setup begin on an existing journal: %d", w.Code)
	}
	e.twoStep(t, "encrypt", passA)
	if st := state(t, e); st.State != vault.StateOpen || !st.Encrypted {
		t.Fatalf("after encrypt: %+v", st)
	}
	w := e.do(req{method: "GET", path: "/api/entries"})
	if w.Code != 200 || strings.Count(w.Body.String(), `"id"`) != 3 {
		t.Errorf("entries after encrypt: %d %s", w.Code, w.Body)
	}
	if w := e.vault("POST", "encrypt", `{"mode":"begin","passphrase":"`+passA+`"}`); w.Code != 409 {
		t.Errorf("encrypt twice: %d", w.Code)
	}
	if w := e.vault("POST", "encrypt", `{"mode":"plain"}`); w.Code != 400 {
		t.Errorf("mode plain on encrypt: %d", w.Code)
	}
}

func TestProblemStateOverHTTP(t *testing.T) {
	dir := t.TempDir()
	if err := writeFile(dir+"/vault.json", "garbage"); err != nil {
		t.Fatal(err)
	}
	log := slog.New(slog.DiscardHandler)
	vlt, err := vault.New(t.Context(), dir, vault.Options{Logger: log, KDF: fastKDF})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { vlt.Shutdown(t.Context()) })
	e := &env{srv: New(Options{Port: port, UI: fstest.MapFS{"index.html": {Data: []byte("x")}}, Logger: log, Vault: vlt})}
	st := state(t, e)
	if st.State != vault.StateProblem || st.Problem == nil || st.Problem.Code != "vault_damaged" {
		t.Fatalf("%+v", st)
	}
	if w := e.do(req{method: "GET", path: "/api/entries"}); w.Code != http.StatusLocked || errCode(t, w) != codeVaultProblem {
		t.Errorf("entries: %d %s", w.Code, w.Body)
	}
	if w := e.vault("POST", "setup", `{"mode":"plain"}`); w.Code != http.StatusLocked {
		t.Errorf("setup over a problem: %d", w.Code)
	}
}

func writeFile(path, content string) error { return os.WriteFile(path, []byte(content), 0o600) }
