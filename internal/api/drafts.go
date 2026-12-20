package api

import (
	"net/http"

	"github.com/priyan-ssh/ai-journal/internal/store"
)

// Drafts are the text being typed, saved every second or so. They live in the
// database, never in the browser, so an encrypted journal stays encrypted.
//
// Every save carries editor_id and seq. The server keeps the highest seq from
// the editor that owns the draft, so a save that arrives late is ignored
// ("applied": false) and a second tab gets 409 "draft_taken" instead of
// silently replacing the first one's text.

type draftRequest struct {
	EntryID       string `json:"entry_id"`
	Title         string `json:"title"`
	Content       string `json:"content"`
	EntryDate     string `json:"entry_date"`
	TZOffsetMin   *int   `json:"tz_offset_min"`
	BaseUpdatedAt string `json:"base_updated_at"`
	EditorID      string `json:"editor_id"`
	Seq           int64  `json:"seq"`
	Takeover      bool   `json:"takeover"`
}

func (r draftRequest) write() store.DraftWrite { return store.DraftWrite(r) }

func (s *Server) listDrafts(w http.ResponseWriter, r *http.Request, st *store.Store) {
	list, err := st.ListDrafts(r.Context())
	if err != nil {
		s.writeStoreError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"drafts": list})
}

func (s *Server) getDraft(w http.ResponseWriter, r *http.Request, st *store.Store) {
	d, err := st.GetDraft(r.Context(), r.PathValue("id"))
	if err != nil {
		s.writeStoreError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, d)
}

func (s *Server) putDraft(w http.ResponseWriter, r *http.Request, st *store.Store) {
	var req draftRequest
	if !decodeJSON(w, r, &req) {
		return
	}
	d, applied, err := st.PutDraft(r.Context(), r.PathValue("id"), req.write())
	if err != nil {
		s.writeStoreError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"draft": d, "applied": applied})
}

// deleteDraft discards a draft. One with photos is refused (409
// "draft_has_photos") unless the request says ?photos=delete: the owner has to
// have been told that the photos go with it.
func (s *Server) deleteDraft(w http.ResponseWriter, r *http.Request, st *store.Store) {
	var err error
	if r.URL.Query().Get("photos") == "delete" {
		err = st.DiscardDraft(r.Context(), r.PathValue("id"))
	} else {
		err = st.DeleteDraft(r.Context(), r.PathValue("id"))
	}
	if err != nil {
		s.writeStoreError(w, err)
		return
	}
	s.removeDeleted(r.Context(), st)
	w.WriteHeader(http.StatusNoContent)
}

type publishRequest struct {
	draftRequest
	NewEntryID string `json:"new_entry_id"`
}

// publishDraft saves the text as an entry and deletes the draft in one
// transaction. 201 means a new entry, 200 an updated one or one that this same
// request had already saved. 409 "conflict" means the entry changed since the
// draft started; the text is kept as the draft.
func (s *Server) publishDraft(w http.ResponseWriter, r *http.Request, st *store.Store) {
	var req publishRequest
	if !decodeJSON(w, r, &req) {
		return
	}
	e, created, err := st.PublishDraft(r.Context(), r.PathValue("id"),
		store.Publish{DraftWrite: req.write(), NewEntryID: req.NewEntryID})
	if err != nil {
		s.writeStoreError(w, err)
		return
	}
	status := http.StatusOK
	if created {
		status = http.StatusCreated
	}
	writeJSON(w, status, e)
}
