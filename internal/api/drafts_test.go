package api

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"testing/fstest"
	"time"

	"github.com/priyan-ssh/ai-journal/internal/store"
	"github.com/priyan-ssh/ai-journal/internal/vault"
)

const (
	draftOne = "01930000-0000-7000-8000-0000000000d1"
	editorA  = "01930000-0000-7000-8000-00000000000a"
	editorB  = "01930000-0000-7000-8000-00000000000b"
	newEntry = "01930000-0000-7000-8000-0000000000e1"
	moodOne  = "01930000-0000-7000-8000-0000000000a1"
)

func body(t *testing.T, v map[string]any) string {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func draftBody(t *testing.T, editor string, seq int, text string, extra map[string]any) string {
	m := map[string]any{"title": "T", "content": text, "entry_date": "2026-12-19", "editor_id": editor, "seq": seq}
	for k, v := range extra {
		m[k] = v
	}
	return body(t, m)
}

type draftReply struct {
	Draft   store.Draft `json:"draft"`
	Applied bool        `json:"applied"`
}

func TestDraftEndpoints(t *testing.T) {
	e := newEnv(t, true)
	put := func(editor string, seq int, text string, extra map[string]any) *httptest.ResponseRecorder {
		return e.do(req{method: "PUT", path: "/api/drafts/" + draftOne, body: draftBody(t, editor, seq, text, extra)})
	}

	if w := e.do(req{method: "GET", path: "/api/drafts/" + draftOne}); w.Code != 404 {
		t.Errorf("missing draft: %d", w.Code)
	}
	r := put(editorA, 1, "first", nil)
	if r.Code != 200 {
		t.Fatalf("put: %d %s", r.Code, r.Body)
	}
	// The same request again, and a late older one.
	put(editorA, 3, "third", nil)
	if got := decode[draftReply](t, put(editorA, 3, "third", nil)); !got.Applied {
		t.Error("an identical retry was not reported as applied")
	}
	late := decode[draftReply](t, put(editorA, 2, "second", nil))
	if late.Applied || late.Draft.Content != "third" {
		t.Errorf("late save: %+v", late)
	}

	// Another tab gets a clear refusal, and can take over on purpose.
	if r := put(editorB, 4, "B", nil); r.Code != 409 || errCode(t, r) != codeDraftTaken {
		t.Errorf("second editor: %d %s", r.Code, r.Body)
	}
	if r := put(editorB, 4, "B", map[string]any{"takeover": true}); r.Code != 200 {
		t.Errorf("takeover: %d %s", r.Code, r.Body)
	}

	list := decode[struct{ Drafts []store.DraftSummary }](t, e.do(req{method: "GET", path: "/api/drafts"}))
	if len(list.Drafts) != 1 || list.Drafts[0].Snippet != "B" {
		t.Errorf("list: %+v", list)
	}
	got := decode[store.Draft](t, e.do(req{method: "GET", path: "/api/drafts/" + draftOne}))
	if got.Content != "B" || got.EditorID != editorB || got.Seq != 4 {
		t.Errorf("get: %+v", got)
	}

	// Validation errors name the field and never echo the text.
	for name, b := range map[string]string{
		"no editor":   `{"content":"` + marker + `","entry_date":"2026-12-19","seq":1}`,
		"no seq":      `{"content":"` + marker + `","entry_date":"2026-12-19","editor_id":"` + editorA + `"}`,
		"unknown key": `{"content":"x","entry_date":"2026-12-19","editor_id":"` + editorA + `","seq":1,"x":1}`,
		"no date":     `{"content":"` + marker + `","editor_id":"` + editorA + `","seq":1}`,
	} {
		w := e.do(req{method: "PUT", path: "/api/drafts/" + draftOne, body: b})
		if w.Code != 400 || strings.Contains(w.Body.String(), marker) {
			t.Errorf("%s: %d %s", name, w.Code, w.Body)
		}
	}
	if w := e.do(req{method: "PUT", path: "/api/drafts/not-an-id", body: draftBody(t, editorA, 1, "x", nil)}); w.Code != 400 {
		t.Errorf("bad id: %d", w.Code)
	}

	if w := e.do(req{method: "DELETE", path: "/api/drafts/" + draftOne}); w.Code != 204 {
		t.Errorf("delete: %d", w.Code)
	}
	w := e.do(req{method: "DELETE", path: "/api/drafts/" + draftOne})
	if w.Code != 404 || errCode(t, w) != codeNotFound || !strings.Contains(w.Body.String(), "already deleted") {
		t.Errorf("second delete: %d %s", w.Code, w.Body)
	}
}

func TestPublishEndpoint(t *testing.T) {
	e := newEnv(t, true)
	pub := func(extra map[string]any) *httptest.ResponseRecorder {
		return e.do(req{method: "POST", path: "/api/drafts/" + draftOne + "/publish", body: draftBody(t, editorA, 2, "the text", extra)})
	}
	e.do(req{method: "PUT", path: "/api/drafts/" + draftOne, body: draftBody(t, editorA, 1, "typing", nil)})

	w := pub(map[string]any{"new_entry_id": newEntry})
	if w.Code != 201 {
		t.Fatalf("publish: %d %s", w.Code, w.Body)
	}
	first := decode[store.Entry](t, w)
	// The response was lost; the browser asks again.
	w = pub(map[string]any{"new_entry_id": newEntry})
	if w.Code != 200 || decode[store.Entry](t, w) != first {
		t.Errorf("retry: %d %s", w.Code, w.Body)
	}
	if w := e.do(req{method: "GET", path: "/api/drafts/" + draftOne}); w.Code != 404 {
		t.Errorf("draft after publish: %d", w.Code)
	}

	// Another tab changed the entry; this one is refused and keeps its text.
	other := e.do(req{method: "PUT", path: "/api/entries/" + newEntry, body: `{"content":"other tab","entry_date":"2026-12-19","expected_updated_at":"` + first.UpdatedAt + `"}`})
	if other.Code != 200 {
		t.Fatal(other.Code, other.Body)
	}
	w = e.do(req{method: "POST", path: "/api/drafts/" + draftOne + "/publish",
		body: draftBody(t, editorA, 3, "mine", map[string]any{"entry_id": newEntry, "base_updated_at": first.UpdatedAt})})
	if w.Code != 409 || errCode(t, w) != codeConflict {
		t.Fatalf("conflict: %d %s", w.Code, w.Body)
	}
	if got := decode[store.Draft](t, e.do(req{method: "GET", path: "/api/drafts/" + draftOne})); got.Content != "mine" {
		t.Errorf("draft after conflict: %+v", got)
	}
	if got := decode[store.Entry](t, e.do(req{method: "GET", path: "/api/entries/" + newEntry})); got.Content != "other tab" {
		t.Errorf("entry after conflict: %q", got.Content)
	}

	// An entry that is gone gives its own code, and the draft cascades.
	e.do(req{method: "DELETE", path: "/api/entries/" + newEntry})
	w = e.do(req{method: "POST", path: "/api/drafts/" + draftOne + "/publish",
		body: draftBody(t, editorA, 4, "mine", map[string]any{"entry_id": newEntry, "base_updated_at": first.UpdatedAt})})
	if w.Code != 404 || errCode(t, w) != codeEntryGone {
		t.Errorf("deleted entry: %d %s", w.Code, w.Body)
	}
}

func TestMoodEndpoints(t *testing.T) {
	e := newEnv(t, true)
	entry := decode[store.Entry](t, e.post(`{"content":"x"}`))
	w := e.do(req{method: "POST", path: "/api/mood", body: body(t, map[string]any{
		"id": moodOne, "score": 4, "emotions": []string{"calm", "tired"}, "energy": 2, "sleep_hours": 6.5,
		"note": "ok", "entry_id": entry.ID, "tz_offset_min": -300, "logged_at": "2026-12-19T08:00:00.000Z"})})
	if w.Code != 201 {
		t.Fatalf("create: %d %s", w.Code, w.Body)
	}
	m := decode[store.Mood](t, w)
	if m.Score != 4 || len(m.Emotions) != 2 || *m.Energy != 2 || *m.EntryID != entry.ID {
		t.Errorf("mood: %+v", m)
	}
	if w := e.do(req{method: "POST", path: "/api/mood", body: `{"id":"` + moodOne + `","score":1}`}); w.Code != 200 {
		t.Errorf("same id again: %d", w.Code)
	}
	list := decode[struct {
		Moods      []store.Mood `json:"moods"`
		NextCursor *string      `json:"next_cursor"`
	}](t, e.do(req{method: "GET", path: "/api/mood?limit=1"}))
	if len(list.Moods) != 1 || list.NextCursor != nil || list.Moods[0].Score != 4 {
		t.Errorf("list: %+v", list)
	}
	e.do(req{method: "POST", path: "/api/mood", body: `{"score":2,"logged_at":"2026-12-20T08:00:00.000Z"}`})
	page := decode[struct {
		Moods      []store.Mood `json:"moods"`
		NextCursor *string      `json:"next_cursor"`
	}](t, e.do(req{method: "GET", path: "/api/mood?limit=1"}))
	if page.NextCursor == nil || page.Moods[0].Score != 2 {
		t.Fatalf("page 1: %+v", page)
	}
	page = decode[struct {
		Moods      []store.Mood `json:"moods"`
		NextCursor *string      `json:"next_cursor"`
	}](t, e.do(req{method: "GET", path: "/api/mood?limit=1&cursor=" + *page.NextCursor}))
	if page.NextCursor != nil || page.Moods[0].ID != moodOne {
		t.Errorf("page 2: %+v", page)
	}

	w = e.do(req{method: "PUT", path: "/api/mood/" + moodOne, body: `{"score":5,"emotions":["glad"]}`})
	if got := decode[store.Mood](t, w); w.Code != 200 || got.Score != 5 || got.EntryID != nil {
		t.Errorf("update: %d %+v", w.Code, got)
	}
	for _, b := range []string{`{"score":0}`, `{"score":3,"energy":9}`, `{"score":3,"emotions":["a","A"]}`, `{"score":3,"sleep_hours":25}`, `{"score":3,"x":1}`} {
		if w := e.do(req{method: "POST", path: "/api/mood", body: b}); w.Code != 400 {
			t.Errorf("%s: %d", b, w.Code)
		}
	}
	if w := e.do(req{method: "GET", path: "/api/mood?limit=0"}); w.Code != 400 {
		t.Errorf("limit 0: %d", w.Code)
	}

	// Deleting the entry unlinks the mood.
	e.do(req{method: "POST", path: "/api/mood", body: `{"id":"01930000-0000-7000-8000-0000000000a2","score":3,"entry_id":"` + entry.ID + `"}`})
	e.do(req{method: "DELETE", path: "/api/entries/" + entry.ID})
	got := decode[store.Mood](t, e.do(req{method: "GET", path: "/api/mood/01930000-0000-7000-8000-0000000000a2"}))
	if got.EntryID != nil {
		t.Errorf("mood still linked: %+v", got)
	}

	if w := e.do(req{method: "DELETE", path: "/api/mood/" + moodOne}); w.Code != 204 {
		t.Errorf("delete: %d", w.Code)
	}
	w = e.do(req{method: "DELETE", path: "/api/mood/" + moodOne})
	if w.Code != 404 || errCode(t, w) != codeNotFound {
		t.Errorf("second delete: %d", w.Code)
	}
	for _, r := range []req{{method: "GET", path: "/api/mood/" + moodOne}, {method: "PUT", path: "/api/mood/" + moodOne, body: `{"score":3}`}} {
		if w := e.do(r); w.Code != 404 {
			t.Errorf("%s after delete: %d", r.method, w.Code)
		}
	}
}

func TestDraftsAndMoodAreLockedAndNoStore(t *testing.T) {
	e := newEnv(t, false)
	for _, r := range []req{
		{method: "GET", path: "/api/drafts"},
		{method: "PUT", path: "/api/drafts/" + draftOne, body: draftBody(t, editorA, 1, "x", nil)},
		{method: "POST", path: "/api/drafts/" + draftOne + "/publish", body: draftBody(t, editorA, 1, "x", map[string]any{"new_entry_id": newEntry})},
		{method: "GET", path: "/api/mood"},
		{method: "POST", path: "/api/mood", body: `{"score":3}`},
	} {
		w := e.do(r)
		if w.Code != http.StatusLocked || errCode(t, w) != codeLocked || w.Header().Get("Cache-Control") != "no-store" {
			t.Errorf("%s %s while locked: %d", r.method, r.path, w.Code)
		}
	}
}

func TestNoDraftOrMoodTextInLogs(t *testing.T) {
	e := newEnv(t, true)
	text := marker + "-draft-text"
	e.do(req{method: "PUT", path: "/api/drafts/" + draftOne, body: draftBody(t, editorA, 1, text, nil)})
	e.do(req{method: "PUT", path: "/api/drafts/" + draftOne, body: draftBody(t, editorB, 2, text, nil)}) // refused
	e.do(req{method: "PUT", path: "/api/drafts/" + draftOne, body: `{"content":"` + text})               // broken JSON
	e.do(req{method: "POST", path: "/api/drafts/" + draftOne + "/publish", body: draftBody(t, editorA, 2, text, map[string]any{"new_entry_id": newEntry})})
	e.do(req{method: "POST", path: "/api/mood", body: `{"score":3,"note":"` + text + `","emotions":["` + marker + `"]}`})
	e.do(req{method: "POST", path: "/api/mood", body: `{"score":99,"note":"` + text + `"}`})
	e.do(req{method: "DELETE", path: "/api/drafts/" + draftOne})

	logs := e.logs.String()
	for _, leak := range []string{marker, draftOne, newEntry, editorA} {
		if strings.Contains(logs, leak) {
			t.Errorf("logs contain %q:\n%s", leak, logs)
		}
	}
	if !strings.Contains(logs, "PUT /api/drafts/{id}") || !strings.Contains(logs, "POST /api/mood") {
		t.Errorf("routes are missing from the log:\n%s", logs)
	}
}

// Autosave is real use: typing in an open encrypted journal must keep it from
// locking, even if nothing else tells the server the owner is there.
func TestAutosaveKeepsTheJournalOpen(t *testing.T) {
	var offset atomic.Int64
	start := time.Date(2026, 12, 19, 10, 0, 0, 0, time.UTC)
	now := func() time.Time { return start.Add(time.Duration(offset.Load())) }
	log := slog.New(slog.DiscardHandler)
	vlt, err := vault.New(t.Context(), t.TempDir(), vault.Options{
		Logger: log, KDF: fastKDF, Now: now, IdleTimeout: time.Minute, CheckEvery: time.Hour,
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { vlt.Shutdown(context.Background()) })
	p, err := vlt.Begin(false, []byte("correct horse battery staple"))
	if err != nil {
		t.Fatal(err)
	}
	parts := strings.Split(string(p.RecoveryKey), "-")
	groups := [][]byte{[]byte(parts[p.ConfirmGroups[0]-1]), []byte(parts[p.ConfirmGroups[1]-1])}
	if _, err := vlt.Confirm(t.Context(), false, p.Token, groups); err != nil {
		t.Fatal(err)
	}
	e := &env{srv: New(Options{Port: port, UI: fstest.MapFS{"index.html": {Data: []byte("x")}}, Logger: log, Vault: vlt})}

	for i := range 4 { // 4 x 40 s is well past the one-minute limit
		offset.Add(int64(40 * time.Second))
		w := e.do(req{method: "PUT", path: "/api/drafts/" + draftOne, body: draftBody(t, editorA, i+1, fmt.Sprint("text ", i), nil)})
		if w.Code != 200 {
			t.Fatalf("autosave %d: %d %s", i, w.Code, w.Body)
		}
	}
	// Reading alone does not count: after a minute of that, it locks.
	offset.Add(int64(2 * time.Minute))
	if w := e.do(req{method: "GET", path: "/api/drafts/" + draftOne}); w.Code != http.StatusLocked {
		t.Errorf("idle read: %d, want locked", w.Code)
	}
}
