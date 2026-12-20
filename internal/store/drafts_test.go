package store

import (
	"errors"
	"fmt"
	"io/fs"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"testing/fstest"
)

const (
	idD1     = "0193abcd-0000-7000-8000-0000000000d1"
	idD2     = "0193abcd-0000-7000-8000-0000000000d2"
	editorA  = "0193abcd-0000-7000-8000-00000000000a"
	editorB  = "0193abcd-0000-7000-8000-00000000000b"
	idNew    = "0193abcd-0000-7000-8000-0000000000e1"
	idNewTwo = "0193abcd-0000-7000-8000-0000000000e2"
)

func newDraft(editor string, seq int64, text string) DraftWrite {
	return DraftWrite{Title: "t", Content: text, EntryDate: "2026-12-19", EditorID: editor, Seq: seq}
}

func countRows(t *testing.T, s *Store, table string) int {
	t.Helper()
	var n int
	if err := s.db.QueryRow(`SELECT count(*) FROM ` + table).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

func TestDraftSaveIsIdempotent(t *testing.T) {
	s := openStore(t, t.TempDir())
	w := newDraft(editorA, 1, "hello")
	for i := range 3 {
		d, applied, err := s.PutDraft(t.Context(), idD1, w)
		if err != nil || !applied || d.Content != "hello" || d.Seq != 1 {
			t.Fatalf("try %d: %+v applied=%v err=%v", i, d, applied, err)
		}
	}
	if n := countRows(t, s, "drafts"); n != 1 {
		t.Errorf("%d drafts, want 1", n)
	}
}

func TestOlderAutosaveCannotOverwriteNewerText(t *testing.T) {
	s := openStore(t, t.TempDir())
	ctx := t.Context()
	// The request with seq 3 overtakes the one with seq 2.
	if _, applied, err := s.PutDraft(ctx, idD1, newDraft(editorA, 3, "newest")); err != nil || !applied {
		t.Fatal(applied, err)
	}
	d, applied, err := s.PutDraft(ctx, idD1, newDraft(editorA, 2, "older"))
	if err != nil || applied {
		t.Fatalf("older autosave: applied=%v err=%v", applied, err)
	}
	if d.Content != "newest" || d.Seq != 3 {
		t.Errorf("stored %q seq %d", d.Content, d.Seq)
	}
	// Same number, different text, is not a retry either.
	if _, applied, _ := s.PutDraft(ctx, idD1, newDraft(editorA, 3, "other")); applied {
		t.Error("same seq with other text was applied")
	}
	got, _ := s.GetDraft(ctx, idD1)
	if got.Content != "newest" {
		t.Errorf("content = %q", got.Content)
	}
}

func TestSecondEditorCannotSilentlyOverwrite(t *testing.T) {
	s := openStore(t, t.TempDir())
	ctx := t.Context()
	s.PutDraft(ctx, idD1, newDraft(editorA, 5, "tab A text"))

	for _, seq := range []int64{1, 6, 100} {
		_, _, err := s.PutDraft(ctx, idD1, newDraft(editorB, seq, "tab B text"))
		if !errors.Is(err, ErrDraftTaken) {
			t.Errorf("seq %d: error = %v, want ErrDraftTaken", seq, err)
		}
	}
	if got, _ := s.GetDraft(ctx, idD1); got.Content != "tab A text" || got.EditorID != editorA {
		t.Errorf("draft changed: %+v", got)
	}

	// Taking over on purpose works, with a newer number only.
	w := newDraft(editorB, 5, "tab B text")
	w.Takeover = true
	if _, _, err := s.PutDraft(ctx, idD1, w); !errors.Is(err, ErrDraftTaken) {
		t.Errorf("takeover with an old seq: %v", err)
	}
	w.Seq = 6
	if d, applied, err := s.PutDraft(ctx, idD1, w); err != nil || !applied || d.EditorID != editorB {
		t.Fatalf("takeover: %+v %v %v", d, applied, err)
	}
	// Now A is the one that is refused.
	if _, _, err := s.PutDraft(ctx, idD1, newDraft(editorA, 7, "late")); !errors.Is(err, ErrDraftTaken) {
		t.Errorf("old owner after takeover: %v", err)
	}
}

func TestDraftOfAnEntryRemembersItsBase(t *testing.T) {
	s := openStore(t, t.TempDir())
	ctx := t.Context()
	e, _, _ := s.CreateEntry(ctx, NewEntry{Content: "v1", EntryDate: "2026-12-19"})
	w := newDraft(editorA, 1, "v2")
	w.EntryID, w.BaseUpdatedAt = e.ID, e.UpdatedAt
	d, _, err := s.PutDraft(ctx, idD1, w)
	if err != nil || d.EntryID == nil || *d.EntryID != e.ID || d.BaseUpdatedAt == nil || *d.BaseUpdatedAt != e.UpdatedAt {
		t.Fatalf("%+v %v", d, err)
	}

	// The entry changes elsewhere; the draft still remembers where it started.
	s.UpdateEntry(ctx, e.ID, EntryUpdate{Content: "other", EntryDate: "2026-12-19", ExpectedUpdatedAt: e.UpdatedAt})
	got, _ := s.GetDraft(ctx, idD1)
	if *got.BaseUpdatedAt != e.UpdatedAt {
		t.Errorf("base = %q, want %q", *got.BaseUpdatedAt, e.UpdatedAt)
	}

	w.Seq = 2
	w.EntryID = idA
	if _, _, err := s.PutDraft(ctx, idD2, w); !errors.Is(err, ErrEntryGone) {
		t.Errorf("draft of a missing entry: %v", err)
	}

	// Deleting the entry takes its drafts with it.
	s.DeleteEntry(ctx, e.ID)
	if _, err := s.GetDraft(ctx, idD1); !errors.Is(err, ErrNotFound) {
		t.Errorf("draft survived its entry: %v", err)
	}
}

func TestDraftValidation(t *testing.T) {
	s := openStore(t, t.TempDir())
	ok := newDraft(editorA, 1, "x")
	mut := func(f func(*DraftWrite)) DraftWrite { w := ok; f(&w); return w }
	cases := map[string]DraftWrite{
		"long content":       mut(func(w *DraftWrite) { w.Content = strings.Repeat("a", maxContentBytes+1) }),
		"long title":         mut(func(w *DraftWrite) { w.Title = strings.Repeat("a", maxTitleBytes+1) }),
		"nul":                mut(func(w *DraftWrite) { w.Content = "a\x00" }),
		"invalid utf-8":      mut(func(w *DraftWrite) { w.Content = "\xff" }),
		"no date":            mut(func(w *DraftWrite) { w.EntryDate = "" }),
		"bad date":           mut(func(w *DraftWrite) { w.EntryDate = "2026-02-30" }),
		"bad offset":         mut(func(w *DraftWrite) { w.TZOffsetMin = new(int); *w.TZOffsetMin = 900 }),
		"no editor":          mut(func(w *DraftWrite) { w.EditorID = "" }),
		"zero seq":           mut(func(w *DraftWrite) { w.Seq = 0 }),
		"huge seq":           mut(func(w *DraftWrite) { w.Seq = maxSeq + 1 }),
		"base without id":    mut(func(w *DraftWrite) { w.BaseUpdatedAt = "2026-12-19T10:30:00.000Z" }),
		"entry without base": mut(func(w *DraftWrite) { w.EntryID = idA }),
		"bad base":           mut(func(w *DraftWrite) { w.EntryID, w.BaseUpdatedAt = idA, "yesterday" }),
	}
	for name, w := range cases {
		_, _, err := s.PutDraft(t.Context(), idD1, w)
		var inv InvalidError
		if !errors.As(err, &inv) {
			t.Errorf("%s: %v, want InvalidError", name, err)
		}
	}
	if _, _, err := s.PutDraft(t.Context(), "nope", ok); err == nil {
		t.Error("bad draft id accepted")
	}
	if n := countRows(t, s, "drafts"); n != 0 {
		t.Errorf("%d drafts stored from bad requests", n)
	}
}

func TestListAndDeleteDrafts(t *testing.T) {
	s := openStore(t, t.TempDir())
	ctx := t.Context()
	if list, err := s.ListDrafts(ctx); err != nil || list == nil || len(list) != 0 {
		t.Fatalf("empty list: %v %v", list, err)
	}
	s.PutDraft(ctx, idD1, newDraft(editorA, 1, strings.Repeat("x", 500)))
	list, _ := s.ListDrafts(ctx)
	if len(list) != 1 || len(list[0].Snippet) != 200 {
		t.Errorf("list: %+v", list)
	}
	if err := s.DeleteDraft(ctx, idD1); err != nil {
		t.Fatal(err)
	}
	if err := s.DeleteDraft(ctx, idD1); !errors.Is(err, ErrNotFound) {
		t.Errorf("second delete: %v", err)
	}
}

func publishNew(editor string, seq int64, text, entryID string) Publish {
	return Publish{DraftWrite: newDraft(editor, seq, text), NewEntryID: entryID}
}

func TestPublishCreatesEntryAndRemovesDraft(t *testing.T) {
	s := openStore(t, t.TempDir())
	ctx := t.Context()
	s.PutDraft(ctx, idD1, newDraft(editorA, 1, "typing"))
	e, created, err := s.PublishDraft(ctx, idD1, publishNew(editorA, 2, "final text", idNew))
	if err != nil || !created || e.ID != idNew || e.Content != "final text" {
		t.Fatalf("%+v %v %v", e, created, err)
	}
	if n := countRows(t, s, "drafts"); n != 0 {
		t.Errorf("%d drafts left", n)
	}
}

func TestPublishTwiceIsHarmless(t *testing.T) {
	s := openStore(t, t.TempDir())
	ctx := t.Context()
	p := publishNew(editorA, 2, "final text", idNew)
	first, created, err := s.PublishDraft(ctx, idD1, p)
	if err != nil || !created {
		t.Fatal(created, err)
	}
	// The response was lost, so the browser asks again with the same request.
	again, created, err := s.PublishDraft(ctx, idD1, p)
	if err != nil || created || again != first {
		t.Fatalf("retry: %+v created=%v err=%v", again, created, err)
	}
	if n := countRows(t, s, "entries"); n != 1 {
		t.Errorf("%d entries, want 1", n)
	}
	if n := countRows(t, s, "drafts"); n != 0 {
		t.Errorf("a retry left %d drafts", n)
	}
}

func TestPublishConcurrentRetriesMakeOneEntry(t *testing.T) {
	s := openStore(t, t.TempDir())
	var wg sync.WaitGroup
	var mu sync.Mutex
	made := 0
	for range 8 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			_, created, err := s.PublishDraft(t.Context(), idD1, publishNew(editorA, 2, "same", idNew))
			if err != nil {
				t.Error(err)
			}
			mu.Lock()
			if created {
				made++
			}
			mu.Unlock()
		}()
	}
	wg.Wait()
	if made != 1 || countRows(t, s, "entries") != 1 || countRows(t, s, "drafts") != 0 {
		t.Errorf("made=%d entries=%d drafts=%d", made, countRows(t, s, "entries"), countRows(t, s, "drafts"))
	}
}

func TestPublishNewIDWithOtherTextConflicts(t *testing.T) {
	s := openStore(t, t.TempDir())
	ctx := t.Context()
	s.PublishDraft(ctx, idD1, publishNew(editorA, 2, "first", idNew))
	_, _, err := s.PublishDraft(ctx, idD1, publishNew(editorA, 3, "more text typed after", idNew))
	if !errors.Is(err, ErrConflict) {
		t.Fatalf("error = %v, want ErrConflict", err)
	}
	// The text is not lost: it is the draft again, and the entry is untouched.
	d, gerr := s.GetDraft(ctx, idD1)
	if gerr != nil || d.Content != "more text typed after" {
		t.Errorf("draft: %+v %v", d, gerr)
	}
	if e, _ := s.GetEntry(ctx, idNew); e.Content != "first" {
		t.Errorf("entry = %q", e.Content)
	}
}

func publishEdit(e Entry, editor string, seq int64, text string) Publish {
	w := newDraft(editor, seq, text)
	w.EntryID, w.BaseUpdatedAt = e.ID, e.UpdatedAt
	return Publish{DraftWrite: w}
}

func TestPublishUpdatesEntry(t *testing.T) {
	s := openStore(t, t.TempDir())
	ctx := t.Context()
	e, _, _ := s.CreateEntry(ctx, NewEntry{Content: "v1", EntryDate: "2026-12-19"})
	p := publishEdit(e, editorA, 1, "v2")
	got, created, err := s.PublishDraft(ctx, idD1, p)
	if err != nil || created || got.Content != "v2" || got.UpdatedAt <= e.UpdatedAt {
		t.Fatalf("%+v %v %v", got, created, err)
	}
	// Same request again: the entry already holds this text, so it succeeds.
	again, _, err := s.PublishDraft(ctx, idD1, p)
	if err != nil || again != got {
		t.Fatalf("retry: %+v %v", again, err)
	}
	if countRows(t, s, "drafts") != 0 {
		t.Error("draft left behind")
	}
}

func TestPublishUnderConflictKeepsBothVersions(t *testing.T) {
	s := openStore(t, t.TempDir())
	ctx := t.Context()
	e, _, _ := s.CreateEntry(ctx, NewEntry{Content: "v1", EntryDate: "2026-12-19"})
	// Another tab saves first.
	other, err := s.UpdateEntry(ctx, e.ID, EntryUpdate{Content: "from the other tab", EntryDate: "2026-12-19", ExpectedUpdatedAt: e.UpdatedAt})
	if err != nil {
		t.Fatal(err)
	}
	_, _, err = s.PublishDraft(ctx, idD1, publishEdit(e, editorA, 1, "mine"))
	if !errors.Is(err, ErrConflict) {
		t.Fatalf("error = %v, want ErrConflict", err)
	}
	if got, _ := s.GetEntry(ctx, e.ID); got != other {
		t.Errorf("entry changed: %+v", got)
	}
	d, err := s.GetDraft(ctx, idD1)
	if err != nil || d.Content != "mine" || *d.BaseUpdatedAt != e.UpdatedAt {
		t.Errorf("draft was not kept: %+v %v", d, err)
	}

	// "Keep mine": publish again on top of the version that is there now.
	got, _, err := s.PublishDraft(ctx, idD1, publishEdit(other, editorA, 2, "mine"))
	if err != nil || got.Content != "mine" {
		t.Fatalf("keep mine: %+v %v", got, err)
	}
	// "Save mine as a new entry" works from a conflict too.
	p := publishNew(editorA, 3, "mine, as a copy", idNewTwo)
	if _, created, err := s.PublishDraft(ctx, idD2, p); err != nil || !created {
		t.Fatalf("as new: %v %v", created, err)
	}
	if countRows(t, s, "entries") != 2 || countRows(t, s, "drafts") != 0 {
		t.Errorf("entries=%d drafts=%d", countRows(t, s, "entries"), countRows(t, s, "drafts"))
	}
}

func TestPublishRefusals(t *testing.T) {
	s := openStore(t, t.TempDir())
	ctx := t.Context()
	s.PutDraft(ctx, idD1, newDraft(editorA, 5, "A"))
	if _, _, err := s.PublishDraft(ctx, idD1, publishNew(editorB, 6, "B", idNew)); !errors.Is(err, ErrDraftTaken) {
		t.Errorf("other editor: %v", err)
	}
	if _, _, err := s.PublishDraft(ctx, idD1, publishNew(editorA, 4, "old", idNew)); !errors.Is(err, ErrStale) {
		t.Errorf("older seq: %v", err)
	}
	if _, _, err := s.PublishDraft(ctx, idD1, publishNew(editorA, 6, "x", "")); err == nil {
		t.Error("no new_entry_id accepted")
	}
	e := Entry{ID: idA, UpdatedAt: "2026-12-19T10:30:00.000Z"}
	if _, _, err := s.PublishDraft(ctx, idD2, publishEdit(e, editorA, 1, "x")); !errors.Is(err, ErrEntryGone) {
		t.Errorf("entry deleted meanwhile: %v", err)
	}
	if countRows(t, s, "entries") != 0 {
		t.Error("a refused publish made an entry")
	}
	if d, _ := s.GetDraft(ctx, idD1); d.Content != "A" {
		t.Errorf("draft changed to %q", d.Content)
	}
}

// If anything fails after the entry is written, neither change may stay.
func TestPublishIsAtomic(t *testing.T) {
	s := openStore(t, t.TempDir())
	ctx := t.Context()
	s.PutDraft(ctx, idD1, newDraft(editorA, 1, "typing"))
	if _, err := s.db.Exec(`CREATE TRIGGER no_draft_delete BEFORE DELETE ON drafts BEGIN SELECT RAISE(ABORT, 'boom'); END`); err != nil {
		t.Fatal(err)
	}
	if _, _, err := s.PublishDraft(ctx, idD1, publishNew(editorA, 2, "final", idNew)); err == nil {
		t.Fatal("publish succeeded although the draft could not be deleted")
	}
	if n := countRows(t, s, "entries"); n != 0 {
		t.Errorf("%d entries committed without the draft being removed", n)
	}
	if d, err := s.GetDraft(ctx, idD1); err != nil || d.Content != "typing" || d.Seq != 1 {
		t.Errorf("draft = %+v, %v; want the original", d, err)
	}
}

func TestMigrationFromPopulatedVersionOne(t *testing.T) {
	for _, encrypted := range []bool{false, true} {
		t.Run(fmt.Sprintf("encrypted=%v", encrypted), func(t *testing.T) {
			var key []byte
			if encrypted {
				key = make([]byte, 32)
				for i := range key {
					key[i] = byte(i + 1)
				}
			}
			dir := t.TempDir()
			all, _ := fs.Sub(embeddedMigrations, "migrations")
			only1 := fstest.MapFS{"0001_init.sql": &fstest.MapFile{Data: mustRead(t, all, "0001_init.sql")}}
			old := openWith(t, dir, key, only1)
			for _, q := range []string{
				`INSERT INTO entries VALUES ('` + idA + `', 'T', 'kept entry', '2026-12-19', '2026-12-19T10:30:00.000Z', '2026-12-19T10:30:00.000Z', 60)`,
				`INSERT INTO drafts (id, entry_id, title, content, entry_date, updated_at) VALUES ('` + idD1 + `', '` + idA + `', 'T', 'kept draft', '2026-12-19', '2026-12-19T10:31:00.000Z')`,
				`INSERT INTO mood_logs (id, logged_at, score, emotions, energy) VALUES ('` + idD2 + `', '2026-12-19T10:30:00.000Z', 4, '["calm"]', 3)`,
			} {
				if _, err := old.db.Exec(q); err != nil {
					t.Fatal(err)
				}
			}
			old.Close()

			s := openWith(t, dir, key, all)
			if v := userVersion(t, s); v != latestVersion(t) {
				t.Fatalf("user_version = %d", v)
			}
			e, err := s.GetEntry(t.Context(), idA)
			if err != nil || e.Content != "kept entry" {
				t.Errorf("entry: %+v %v", e, err)
			}
			d, err := s.GetDraft(t.Context(), idD1)
			if err != nil || d.Content != "kept draft" || d.Seq != 0 || d.EditorID != "" || d.BaseUpdatedAt != nil {
				t.Errorf("draft: %+v %v", d, err)
			}
			m, err := s.GetMood(t.Context(), idD2)
			if err != nil || m.Score != 4 || len(m.Emotions) != 1 {
				t.Errorf("mood: %+v %v", m, err)
			}
			// A draft from before the migration can be continued by taking it over.
			w := newDraft(editorA, 1, "continued")
			w.Takeover = true
			if _, applied, err := s.PutDraft(t.Context(), idD1, w); err != nil || !applied {
				t.Errorf("continue old draft: %v %v", applied, err)
			}
			if copies, _ := filepath.Glob(filepath.Join(dir, "journal.pre-v1.*.db")); len(copies) != 1 {
				t.Errorf("pre-migration copies: %v", copies)
			}
		})
	}
}

func mustRead(t *testing.T, fsys fs.FS, name string) []byte {
	t.Helper()
	b, err := fs.ReadFile(fsys, name)
	if err != nil {
		t.Fatal(err)
	}
	return b
}
