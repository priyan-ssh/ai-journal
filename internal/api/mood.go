package api

import (
	"net/http"
	"strconv"

	"github.com/priyan-ssh/ai-journal/internal/store"
)

// Mood check-ins. The same id sent twice is saved once. Editing is last write
// wins: a check-in is a few taps, so two tabs editing the same one is not worth
// a conflict screen, and the second save simply replaces the first.

func (s *Server) createMood(w http.ResponseWriter, r *http.Request, st *store.Store) {
	var in store.MoodInput
	if !decodeJSON(w, r, &in) {
		return
	}
	m, created, err := st.CreateMood(r.Context(), in)
	if err != nil {
		s.writeStoreError(w, err)
		return
	}
	status := http.StatusCreated
	if !created {
		status = http.StatusOK // a retry of an earlier save; nothing was changed
	}
	writeJSON(w, status, m)
}

func (s *Server) listMoods(w http.ResponseWriter, r *http.Request, st *store.Store) {
	q := r.URL.Query()
	limit := 0
	if v := q.Get("limit"); v != "" {
		n, err := strconv.Atoi(v)
		if err != nil || n < 1 {
			writeError(w, http.StatusBadRequest, codeInvalid, "limit must be a positive number")
			return
		}
		limit = n
	}
	page, next, err := st.ListMoods(r.Context(), limit, q.Get("cursor"), q.Get("entry_id"))
	if err != nil {
		s.writeStoreError(w, err)
		return
	}
	var nextCursor *string
	if next != "" {
		nextCursor = &next
	}
	writeJSON(w, http.StatusOK, map[string]any{"moods": page, "next_cursor": nextCursor})
}

func (s *Server) getMood(w http.ResponseWriter, r *http.Request, st *store.Store) {
	m, err := st.GetMood(r.Context(), r.PathValue("id"))
	if err != nil {
		s.writeStoreError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, m)
}

func (s *Server) updateMood(w http.ResponseWriter, r *http.Request, st *store.Store) {
	var in store.MoodInput
	if !decodeJSON(w, r, &in) {
		return
	}
	m, err := st.UpdateMood(r.Context(), r.PathValue("id"), in)
	if err != nil {
		s.writeStoreError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, m)
}

func (s *Server) deleteMood(w http.ResponseWriter, r *http.Request, st *store.Store) {
	if err := st.DeleteMood(r.Context(), r.PathValue("id")); err != nil {
		s.writeStoreError(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}
