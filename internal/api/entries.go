package api

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strconv"

	"github.com/priyan-ssh/ai-journal/internal/store"
)

// decodeJSON reads exactly one JSON object. It reports problems without
// echoing any of the input.
func decodeJSON(w http.ResponseWriter, r *http.Request, v any) bool {
	dec := json.NewDecoder(r.Body)
	dec.DisallowUnknownFields()
	err := dec.Decode(v)
	if err == nil {
		if _, err = dec.Token(); errors.Is(err, io.EOF) {
			return true
		}
	}
	var tooLarge *http.MaxBytesError
	if errors.As(err, &tooLarge) {
		writeError(w, http.StatusRequestEntityTooLarge, codeTooLarge, "request body is too large")
	} else {
		writeError(w, http.StatusBadRequest, codeInvalid, "request body is not valid JSON for this endpoint")
	}
	return false
}

type createEntryRequest struct {
	ID          string `json:"id"`
	Title       string `json:"title"`
	Content     string `json:"content"`
	EntryDate   string `json:"entry_date"`
	TZOffsetMin *int   `json:"tz_offset_min"`
}

func (s *Server) createEntry(w http.ResponseWriter, r *http.Request, st *store.Store) {
	var req createEntryRequest
	if !decodeJSON(w, r, &req) {
		return
	}
	e, created, err := st.CreateEntry(r.Context(), store.NewEntry(req))
	if err != nil {
		s.writeStoreError(w, err)
		return
	}
	status := http.StatusCreated
	if !created {
		status = http.StatusOK // a retry of an earlier save; nothing was changed
	}
	writeJSON(w, status, e)
}

func (s *Server) listEntries(w http.ResponseWriter, r *http.Request, st *store.Store) {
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
	page, next, err := st.ListEntries(r.Context(), limit, q.Get("cursor"))
	if err != nil {
		s.writeStoreError(w, err)
		return
	}
	var nextCursor *string
	if next != "" {
		nextCursor = &next
	}
	writeJSON(w, http.StatusOK, map[string]any{"entries": page, "next_cursor": nextCursor})
}

func (s *Server) getEntry(w http.ResponseWriter, r *http.Request, st *store.Store) {
	e, err := st.GetEntry(r.Context(), r.PathValue("id"))
	if err != nil {
		s.writeStoreError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, e)
}

type updateEntryRequest struct {
	Title             string `json:"title"`
	Content           string `json:"content"`
	EntryDate         string `json:"entry_date"`
	ExpectedUpdatedAt string `json:"expected_updated_at"`
}

func (s *Server) updateEntry(w http.ResponseWriter, r *http.Request, st *store.Store) {
	var req updateEntryRequest
	if !decodeJSON(w, r, &req) {
		return
	}
	e, err := st.UpdateEntry(r.Context(), r.PathValue("id"), store.EntryUpdate(req))
	if err != nil {
		s.writeStoreError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, e)
}

func (s *Server) deleteEntry(w http.ResponseWriter, r *http.Request, st *store.Store) {
	if err := st.DeleteEntry(r.Context(), r.PathValue("id")); err != nil {
		s.writeStoreError(w, err)
		return
	}
	s.removeDeleted(r.Context(), st) // the entry's photos went with it
	w.WriteHeader(http.StatusNoContent)
}
