package store

import (
	"errors"
	"fmt"
	"reflect"
	"strings"
	"testing"
	"time"
)

const (
	moodA = "0193abcd-0000-7000-8000-0000000000a1"
	moodB = "0193abcd-0000-7000-8000-0000000000a2"
)

func ptr[T any](v T) *T { return &v }

func TestMoodCreateAndRead(t *testing.T) {
	s := openStore(t, t.TempDir())
	ctx := t.Context()
	in := MoodInput{ID: moodA, Score: 4, Emotions: []string{" calm ", "Grateful"}, Energy: ptr(2), SleepHours: ptr(7.5),
		Note: "slept well", TZOffsetMin: ptr(330), LoggedAt: "2026-12-19T08:00:00.000Z"}
	m, created, err := s.CreateMood(ctx, in)
	if err != nil || !created {
		t.Fatal(created, err)
	}
	want := Mood{ID: moodA, LoggedAt: "2026-12-19T08:00:00.000Z", TZOffsetMin: ptr(330), Score: 4,
		Emotions: []string{"calm", "Grateful"}, Energy: ptr(2), SleepHours: ptr(7.5), Note: "slept well"}
	if !reflect.DeepEqual(m, want) {
		t.Errorf("got %+v\nwant %+v", m, want)
	}
	got, err := s.GetMood(ctx, moodA)
	if err != nil || !reflect.DeepEqual(got, want) {
		t.Errorf("get: %+v %v", got, err)
	}

	// Only the score is required.
	minimal, _, err := s.CreateMood(ctx, MoodInput{Score: 3})
	if err != nil || minimal.LoggedAt != "2026-12-19T10:30:00.000Z" || minimal.Emotions == nil || len(minimal.Emotions) != 0 || minimal.Energy != nil {
		t.Errorf("minimal: %+v %v", minimal, err)
	}
}

func TestMoodSameIDSavesOnce(t *testing.T) {
	s := openStore(t, t.TempDir())
	first, _, _ := s.CreateMood(t.Context(), MoodInput{ID: moodA, Score: 2})
	again, created, err := s.CreateMood(t.Context(), MoodInput{ID: moodA, Score: 5, Note: "different"})
	if err != nil || created || !reflect.DeepEqual(again, first) {
		t.Errorf("%+v created=%v err=%v", again, created, err)
	}
	if n := countRows(t, s, "mood_logs"); n != 1 {
		t.Errorf("%d rows", n)
	}
}

func TestMoodValidation(t *testing.T) {
	s := openStore(t, t.TempDir())
	ok := MoodInput{Score: 3}
	mut := func(f func(*MoodInput)) MoodInput { in := ok; f(&in); return in }
	many := make([]string, maxEmotions+1)
	for i := range many {
		many[i] = fmt.Sprint("e", i)
	}
	cases := map[string]MoodInput{
		"score 0":          mut(func(m *MoodInput) { m.Score = 0 }),
		"score 6":          mut(func(m *MoodInput) { m.Score = 6 }),
		"energy 0":         mut(func(m *MoodInput) { m.Energy = ptr(0) }),
		"energy 6":         mut(func(m *MoodInput) { m.Energy = ptr(6) }),
		"sleep -1":         mut(func(m *MoodInput) { m.SleepHours = ptr(-1.0) }),
		"sleep 24.5":       mut(func(m *MoodInput) { m.SleepHours = ptr(24.5) }),
		"duplicate":        mut(func(m *MoodInput) { m.Emotions = []string{"calm", "Calm"} }),
		"empty emotion":    mut(func(m *MoodInput) { m.Emotions = []string{"  "} }),
		"long emotion":     mut(func(m *MoodInput) { m.Emotions = []string{strings.Repeat("a", 33)} }),
		"control char":     mut(func(m *MoodInput) { m.Emotions = []string{"a\nb"} }),
		"too many":         mut(func(m *MoodInput) { m.Emotions = many }),
		"long note":        mut(func(m *MoodInput) { m.Note = strings.Repeat("a", maxNoteBytes+1) }),
		"nul in note":      mut(func(m *MoodInput) { m.Note = "a\x00" }),
		"bad time":         mut(func(m *MoodInput) { m.LoggedAt = "2026-12-19 10:00" }),
		"bad offset":       mut(func(m *MoodInput) { m.TZOffsetMin = ptr(-721) }),
		"bad id":           mut(func(m *MoodInput) { m.ID = "x" }),
		"bad entry id":     mut(func(m *MoodInput) { m.EntryID = "x" }),
		"entry is missing": mut(func(m *MoodInput) { m.EntryID = idA }),
	}
	for name, in := range cases {
		_, _, err := s.CreateMood(t.Context(), in)
		var inv InvalidError
		if !errors.As(err, &inv) {
			t.Errorf("%s: %v, want InvalidError", name, err)
		}
	}
	if n := countRows(t, s, "mood_logs"); n != 0 {
		t.Errorf("%d rows from bad input", n)
	}
	// The edges are fine.
	for name, in := range map[string]MoodInput{
		"1/1/0h":  {Score: 1, Energy: ptr(1), SleepHours: ptr(0.0)},
		"5/5/24h": {Score: 5, Energy: ptr(5), SleepHours: ptr(24.0), Emotions: []string{strings.Repeat("é", 32)}},
	} {
		if _, _, err := s.CreateMood(t.Context(), in); err != nil {
			t.Errorf("%s: %v", name, err)
		}
	}
}

func TestMoodUpdateLastWriteWins(t *testing.T) {
	s := openStore(t, t.TempDir())
	ctx := t.Context()
	first, _, _ := s.CreateMood(ctx, MoodInput{ID: moodA, Score: 2, Note: "x", LoggedAt: "2026-12-19T08:00:00.000Z"})
	// Two tabs edit the same check-in: whoever saves last is what stays.
	s.UpdateMood(ctx, moodA, MoodInput{Score: 4, Emotions: []string{"a"}})
	got, err := s.UpdateMood(ctx, moodA, MoodInput{Score: 5, Energy: ptr(3)})
	if err != nil || got.Score != 5 || got.Note != "" || len(got.Emotions) != 0 || *got.Energy != 3 {
		t.Errorf("%+v %v", got, err)
	}
	if got.LoggedAt != first.LoggedAt {
		t.Errorf("logged_at changed to %q", got.LoggedAt)
	}
	moved, _ := s.UpdateMood(ctx, moodA, MoodInput{Score: 5, LoggedAt: "2026-12-18T08:00:00.000Z"})
	if moved.LoggedAt != "2026-12-18T08:00:00.000Z" {
		t.Errorf("logged_at = %q", moved.LoggedAt)
	}
	if _, err := s.UpdateMood(ctx, moodB, MoodInput{Score: 3}); !errors.Is(err, ErrNotFound) {
		t.Errorf("missing: %v", err)
	}
	if _, err := s.UpdateMood(ctx, moodA, MoodInput{Score: 9}); err == nil {
		t.Error("invalid update accepted")
	}
}

func TestMoodDelete(t *testing.T) {
	s := openStore(t, t.TempDir())
	s.CreateMood(t.Context(), MoodInput{ID: moodA, Score: 2})
	if err := s.DeleteMood(t.Context(), moodA); err != nil {
		t.Fatal(err)
	}
	if err := s.DeleteMood(t.Context(), moodA); !errors.Is(err, ErrNotFound) {
		t.Errorf("second delete: %v", err)
	}
	if _, err := s.GetMood(t.Context(), moodA); !errors.Is(err, ErrNotFound) {
		t.Errorf("get: %v", err)
	}
}

func TestMoodLinkedToEntryIsUnlinkedWhenEntryIsDeleted(t *testing.T) {
	s := openStore(t, t.TempDir())
	ctx := t.Context()
	e, _, _ := s.CreateEntry(ctx, NewEntry{Content: "x"})
	m, _, err := s.CreateMood(ctx, MoodInput{ID: moodA, Score: 3, EntryID: e.ID, Note: "keep me"})
	if err != nil || m.EntryID == nil || *m.EntryID != e.ID {
		t.Fatal(m, err)
	}
	if page, _, _ := s.ListMoods(ctx, 0, "", e.ID); len(page) != 1 {
		t.Errorf("by entry: %d", len(page))
	}
	s.DeleteEntry(ctx, e.ID)
	got, err := s.GetMood(ctx, moodA)
	if err != nil || got.EntryID != nil || got.Note != "keep me" {
		t.Errorf("after delete: %+v %v", got, err)
	}
}

func TestMoodPagingKeepsOrderAcrossEqualTimes(t *testing.T) {
	s := openStore(t, t.TempDir())
	ctx := t.Context()
	base := time.Date(2026, 12, 1, 8, 0, 0, 0, time.UTC)
	for i := range 11 {
		// Pairs share a time, so the id has to break ties.
		at := formatTime(base.Add(time.Duration(i/2) * time.Hour))
		if _, _, err := s.CreateMood(ctx, MoodInput{Score: 3, LoggedAt: at}); err != nil {
			t.Fatal(err)
		}
	}
	var got []string
	cursor := ""
	for pages := 0; pages < 20; pages++ {
		page, next, err := s.ListMoods(ctx, 4, cursor, "")
		if err != nil {
			t.Fatal(err)
		}
		for _, m := range page {
			got = append(got, m.ID)
		}
		if next == "" {
			break
		}
		cursor = next
	}
	// Newest time first; within a time the larger id first.
	if len(got) != 11 {
		t.Fatalf("got %d moods", len(got))
	}
	seen := map[string]bool{}
	for i, id := range got {
		if seen[id] {
			t.Errorf("%s twice", id)
		}
		seen[id] = true
		if i > 0 {
			a, _ := s.GetMood(ctx, got[i-1])
			b, _ := s.GetMood(ctx, id)
			if a.LoggedAt < b.LoggedAt || a.LoggedAt == b.LoggedAt && a.ID < b.ID {
				t.Errorf("order broken at %d", i)
			}
		}
	}
	for _, c := range []string{"junk", "MjAyNnx4"} {
		if _, _, err := s.ListMoods(ctx, 0, c, ""); err == nil {
			t.Errorf("cursor %q accepted", c)
		}
	}
}
