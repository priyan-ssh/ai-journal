package store

import (
	"errors"
	"io/fs"
	"strings"
	"testing"
	"testing/fstest"
	"time"

	"github.com/priyan-ssh/ai-journal/internal/media"
)

const (
	idM1 = "0193abcd-0000-7000-8000-0000000000a1"
	idM2 = "0193abcd-0000-7000-8000-0000000000a2"
	idM3 = "0193abcd-0000-7000-8000-0000000000a3"
)

// name makes a file name of the app's own shape.
func name(n byte) string {
	return strings.Repeat(string("0123456789abcdef"[n%16]), 31) + string("0123456789abcdef"[(n/16)%16])
}

func newMedia(id string, n byte) NewMedia {
	ref := func(k byte) media.Ref {
		return media.Ref{Name: name(n*3 + k), Size: 10, SHA256: strings.Repeat("a", 63) + string("0123456789abcdef"[n%16])}
	}
	lat, lon := 1.5, 2.5
	ph := media.FormatHash(0xFFFF)
	taken := "2024-07-14T18:30:05.000Z"
	return NewMedia{Media: Media{ID: id, Mime: media.MimeJPEG, Width: 40, Height: 30, Original: ref(0), Screen: ref(1), Thumb: ref(2), PHash: ph, TakenAt: &taken}, Lat: &lat, Lon: &lon}
}

func onEntry(m NewMedia, e string) NewMedia { m.EntryID = &e; return m }
func onDraft(m NewMedia, d string) NewMedia { m.DraftID = &d; return m }

func seedEntry(t *testing.T, s *Store) {
	t.Helper()
	if _, _, err := s.CreateEntry(t.Context(), NewEntry{ID: idA, Title: "t", Content: "c"}); err != nil {
		t.Fatal(err)
	}
}

func removals(t *testing.T, s *Store) []string {
	t.Helper()
	list, err := s.PendingRemovals(t.Context(), 1000)
	if err != nil {
		t.Fatal(err)
	}
	var out []string
	for _, r := range list {
		out = append(out, r.Dir+"/"+r.Name)
	}
	return out
}

func TestAddAndListMedia(t *testing.T) {
	s := openStore(t, t.TempDir())
	ctx := t.Context()
	seedEntry(t, s)
	m, err := s.AddMedia(ctx, onEntry(newMedia(idM1, 1), idA))
	if err != nil {
		t.Fatal(err)
	}
	if !m.HasLocation || m.CreatedAt == "" || *m.EntryID != idA || m.DraftID != nil || m.Original.Name != name(3) || m.PHash == "" {
		t.Errorf("%+v", m)
	}
	if _, err := s.AddMedia(ctx, onEntry(newMedia(idM2, 2), idA)); err != nil {
		t.Fatal(err)
	}
	list, err := s.ListMedia(ctx, MediaOf{EntryID: idA})
	if err != nil || len(list) != 2 || list[0].ID != idM1 {
		t.Fatalf("%v %v", list, err)
	}
	if l, _ := s.ListMedia(ctx, MediaOf{DraftID: idD1}); len(l) != 0 {
		t.Error("photos of an unrelated draft")
	}
	// The location can be removed, and then only that is gone.
	if err := s.ClearLocation(ctx, idM1); err != nil {
		t.Fatal(err)
	}
	if m, _ := s.GetMedia(ctx, idM1); m.HasLocation || m.TakenAt == nil {
		t.Errorf("after clearing: %+v", m)
	}
	var lat, lon any
	s.db.QueryRow(`SELECT lat, lon FROM media WHERE id = ?`, idM1).Scan(&lat, &lon)
	if lat != nil || lon != nil {
		t.Error("coordinates are still stored")
	}
	if err := s.ClearLocation(ctx, idM3); !errors.Is(err, ErrNotFound) {
		t.Errorf("unknown photo: %v", err)
	}
}

func TestAddMediaRefusals(t *testing.T) {
	s := openStore(t, t.TempDir())
	ctx := t.Context()
	if _, err := s.AddMedia(ctx, onEntry(newMedia(idM1, 1), idA)); !errors.Is(err, ErrEntryGone) {
		t.Errorf("no such entry: %v", err)
	}
	if _, err := s.AddMedia(ctx, onDraft(newMedia(idM1, 1), idD1)); !errors.Is(err, ErrDraftGone) {
		t.Errorf("no such draft: %v", err)
	}
	both := onEntry(onDraft(newMedia(idM1, 1), idD1), idA)
	var invalid InvalidError
	if _, err := s.AddMedia(ctx, both); !errors.As(err, &invalid) {
		t.Errorf("both: %v", err)
	}
	neither := newMedia(idM1, 1)
	if _, err := s.AddMedia(ctx, neither); !errors.As(err, &invalid) {
		t.Errorf("neither: %v", err)
	}
	seedEntry(t, s)
	if _, err := s.AddMedia(ctx, onEntry(newMedia(idM1, 1), idA)); err != nil {
		t.Fatal(err)
	}
	if _, err := s.AddMedia(ctx, onEntry(newMedia(idM1, 2), idA)); err == nil {
		t.Error("the same id twice")
	}
	// The database refuses a file name that could leave the folder, whatever the code does.
	bad := onEntry(newMedia(idM2, 3), idA)
	bad.Original.Name = "../../journal.db"
	if _, err := s.AddMedia(ctx, bad); err == nil {
		t.Error("a path as a file name")
	}
	// A key on one file and not the others is not a state that exists.
	partial := onEntry(newMedia(idM2, 4), idA)
	partial.Original.Key = []byte{1}
	if _, err := s.AddMedia(ctx, partial); err == nil {
		t.Error("one wrapped key out of three")
	}
	if n := countRows(t, s, "media"); n != 1 {
		t.Errorf("%d rows", n)
	}
}

func TestPhotosOfAnEditGoOnTheEntry(t *testing.T) {
	s := openStore(t, t.TempDir())
	seedEntry(t, s)
	w := newDraft(editorA, 1, "edit")
	w.EntryID = idA
	w.BaseUpdatedAt = "2026-12-19T10:30:00.000Z"
	if _, _, err := s.PutDraft(t.Context(), idD1, w); err != nil {
		t.Fatal(err)
	}
	var invalid InvalidError
	if _, err := s.AddMedia(t.Context(), onDraft(newMedia(idM1, 1), idD1)); !errors.As(err, &invalid) {
		t.Errorf("err = %v", err)
	}
}

func TestFindDuplicates(t *testing.T) {
	s := openStore(t, t.TempDir())
	ctx := t.Context()
	seedEntry(t, s)
	a := onEntry(newMedia(idM1, 1), idA)
	a.PHash = media.FormatHash(0x00FF00FF00FF00FF)
	b := onEntry(newMedia(idM2, 2), idA)
	b.PHash = media.FormatHash(0xFFFFFFFFFFFFFFFF)
	s.AddMedia(ctx, a)
	s.AddMedia(ctx, b)
	d, err := s.FindDuplicates(ctx, a.Original.SHA256, 0x00FF00FF00FF00FF, 6)
	if err != nil || len(d) != 1 || d[0].ID != idM1 || !d[0].Exact {
		t.Errorf("exact: %+v %v", d, err)
	}
	d, _ = s.FindDuplicates(ctx, strings.Repeat("0", 64), 0x00FF00FF00FF00F0, 6)
	if len(d) != 1 || d[0].ID != idM1 || d[0].Exact {
		t.Errorf("near: %+v", d)
	}
	if d, _ = s.FindDuplicates(ctx, strings.Repeat("0", 64), 0x5555555555555555, 6); len(d) != 0 {
		t.Errorf("far: %+v", d)
	}
}

func TestDeletingAnEntryListsItsFilesForRemoval(t *testing.T) {
	s := openStore(t, t.TempDir())
	ctx := t.Context()
	seedEntry(t, s)
	m := newMedia(idM1, 1)
	s.AddMedia(ctx, onEntry(m, idA))
	if err := s.DeleteEntry(ctx, idA); err != nil {
		t.Fatal(err)
	}
	if n := countRows(t, s, "media"); n != 0 {
		t.Errorf("%d photos outlived their entry", n)
	}
	got := removals(t, s)
	want := []string{"media/" + m.Original.Name, "thumbs/" + m.Screen.Name, "thumbs/" + m.Thumb.Name}
	if strings.Join(got, ",") != strings.Join(want, ",") {
		t.Errorf("removals %v, want %v", got, want)
	}
	// Forgetting is explicit, and per file.
	list, _ := s.PendingRemovals(ctx, 10)
	if err := s.ForgetRemovals(ctx, []int64{list[0].Seq, list[2].Seq}); err != nil {
		t.Fatal(err)
	}
	if got := removals(t, s); len(got) != 1 {
		t.Errorf("after forgetting two: %v", got)
	}
	// Deleting one photo does the same for that photo only.
	seedEntryTwo(t, s)
	s.AddMedia(ctx, onEntry(newMedia(idM2, 2), idNew))
	s.AddMedia(ctx, onEntry(newMedia(idM3, 3), idNew))
	if _, err := s.db.ExecContext(ctx, `DELETE FROM media_gc`); err != nil {
		t.Fatal(err)
	}
	if err := s.DeleteMedia(ctx, idM2); err != nil {
		t.Fatal(err)
	}
	if got := removals(t, s); len(got) != 3 {
		t.Errorf("one photo: %v", got)
	}
	if err := s.DeleteMedia(ctx, idM2); !errors.Is(err, ErrNotFound) {
		t.Errorf("twice: %v", err)
	}
}

func seedEntryTwo(t *testing.T, s *Store) {
	t.Helper()
	if _, _, err := s.CreateEntry(t.Context(), NewEntry{ID: idNew, Content: "two"}); err != nil {
		t.Fatal(err)
	}
}

func TestDraftPhotoLifecycle(t *testing.T) {
	s := openStore(t, t.TempDir())
	ctx := t.Context()
	s.PutDraft(ctx, idD1, newDraft(editorA, 1, "typing"))
	if _, err := s.AddMedia(ctx, onDraft(newMedia(idM1, 1), idD1)); err != nil {
		t.Fatal(err)
	}
	d, _ := s.GetDraft(ctx, idD1)
	list, _ := s.ListDrafts(ctx)
	if d.PhotoCount != 1 || list[0].PhotoCount != 1 {
		t.Errorf("counts %d %d", d.PhotoCount, list[0].PhotoCount)
	}
	// The draft cannot be deleted by a call that does not know about its photos.
	if err := s.DeleteDraft(ctx, idD1); !errors.Is(err, ErrDraftHasPhotos) {
		t.Fatalf("delete: %v", err)
	}
	if _, err := s.db.Exec(`DELETE FROM drafts WHERE id = ?`, idD1); err == nil {
		t.Error("the database itself let a draft with photos go")
	}
	// Publishing moves them, atomically with the draft's removal.
	e, created, err := s.PublishDraft(ctx, idD1, publishNew(editorA, 2, "final", idNew))
	if err != nil || !created {
		t.Fatal(err)
	}
	if l, _ := s.ListMedia(ctx, MediaOf{EntryID: e.ID}); len(l) != 1 || l[0].DraftID != nil {
		t.Errorf("photos of the entry: %+v", l)
	}
	if l, _ := s.ListMedia(ctx, MediaOf{DraftID: idD1}); len(l) != 0 {
		t.Error("photos left on the draft")
	}
	if got := removals(t, s); len(got) != 0 {
		t.Errorf("publishing queued files for removal: %v", got)
	}
}

func TestPublishConflictKeepsPhotosOnTheDraft(t *testing.T) {
	s := openStore(t, t.TempDir())
	ctx := t.Context()
	seedEntryTwo(t, s)
	s.PutDraft(ctx, idD1, newDraft(editorA, 1, "typing"))
	s.AddMedia(ctx, onDraft(newMedia(idM1, 1), idD1))
	// A retry whose id belongs to an entry with other text is refused, and the draft keeps everything.
	if _, _, err := s.PublishDraft(ctx, idD1, publishNew(editorA, 2, "other text", idNew)); !errors.Is(err, ErrConflict) {
		t.Fatalf("err = %v", err)
	}
	if l, _ := s.ListMedia(ctx, MediaOf{DraftID: idD1}); len(l) != 1 {
		t.Error("the photo left the draft")
	}
	if d, err := s.GetDraft(ctx, idD1); err != nil || d.Content != "other text" || d.PhotoCount != 1 {
		t.Errorf("draft %+v %v", d, err)
	}
}

func TestPublishIsAtomicWithPhotos(t *testing.T) {
	s := openStore(t, t.TempDir())
	ctx := t.Context()
	s.PutDraft(ctx, idD1, newDraft(editorA, 1, "typing"))
	s.AddMedia(ctx, onDraft(newMedia(idM1, 1), idD1))
	s.db.Exec(`CREATE TRIGGER no_draft_delete BEFORE DELETE ON drafts BEGIN SELECT RAISE(ABORT, 'boom'); END`)
	if _, _, err := s.PublishDraft(ctx, idD1, publishNew(editorA, 2, "final", idNew)); err == nil {
		t.Fatal("published")
	}
	if l, _ := s.ListMedia(ctx, MediaOf{DraftID: idD1}); len(l) != 1 {
		t.Error("the photo moved although the publish failed")
	}
	if countRows(t, s, "entries") != 0 {
		t.Error("entry made")
	}
}

func TestDiscardDraftWithPhotos(t *testing.T) {
	s := openStore(t, t.TempDir())
	ctx := t.Context()
	s.PutDraft(ctx, idD1, newDraft(editorA, 1, "typing"))
	m := newMedia(idM1, 1)
	s.AddMedia(ctx, onDraft(m, idD1))
	if err := s.DiscardDraft(ctx, idD1); err != nil {
		t.Fatal(err)
	}
	if countRows(t, s, "drafts") != 0 || countRows(t, s, "media") != 0 {
		t.Error("something is left")
	}
	if got := removals(t, s); len(got) != 3 {
		t.Errorf("files to remove: %v", got)
	}
	if err := s.DiscardDraft(ctx, idD1); !errors.Is(err, ErrNotFound) {
		t.Errorf("twice: %v", err)
	}
	// A draft without photos still deletes the old way.
	s.PutDraft(ctx, idD2, newDraft(editorA, 1, "x"))
	if err := s.DeleteDraft(ctx, idD2); err != nil {
		t.Errorf("plain delete: %v", err)
	}
}

func TestMediaFilesListsAllNames(t *testing.T) {
	s := openStore(t, t.TempDir())
	seedEntry(t, s)
	m := newMedia(idM1, 1)
	s.AddMedia(t.Context(), onEntry(m, idA))
	names, err := s.MediaFiles(t.Context())
	if err != nil || len(names) != 3 {
		t.Fatal(names, err)
	}
	for _, n := range []string{m.Original.Name, m.Screen.Name, m.Thumb.Name} {
		if _, ok := names[n]; !ok {
			t.Errorf("%s missing", n)
		}
	}
}

// The media table of version 2 was never written to; if it has rows anyway the migration must stop and change nothing.
func TestPhotoMigrationRefusesToDropRows(t *testing.T) {
	dir := t.TempDir()
	all, _ := fs.Sub(embeddedMigrations, "migrations")
	two := onlyFirst(t, all, 2)
	old := openWith(t, dir, nil, two)
	if _, err := old.db.Exec(`INSERT INTO media (id, file_name, sha256) VALUES ('` + idM1 + `', 'x', 'y')`); err != nil {
		t.Fatal(err)
	}
	old.Close()
	if _, err := open(t.Context(), dir, nil, all, func() time.Time { return fixedNow }); err == nil {
		t.Fatal("migrated over a photo row")
	}
	again := openWith(t, dir, nil, two)
	if v := userVersion(t, again); v != 2 {
		t.Errorf("user_version = %d", v)
	}
	if n := countRows(t, again, "media"); n != 1 {
		t.Errorf("%d rows", n)
	}
}

// onlyFirst is the first n migrations, as an older version of the app had them.
func onlyFirst(t *testing.T, all fs.FS, n int) fs.FS {
	t.Helper()
	files, err := fs.ReadDir(all, ".")
	if err != nil {
		t.Fatal(err)
	}
	out := fstest.MapFS{}
	for _, f := range files[:n] {
		out[f.Name()] = &fstest.MapFile{Data: mustRead(t, all, f.Name())}
	}
	return out
}
