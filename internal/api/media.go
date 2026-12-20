package api

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"strconv"
	"time"

	"github.com/priyan-ssh/ai-journal/internal/media"
	"github.com/priyan-ssh/ai-journal/internal/store"
	"github.com/priyan-ssh/ai-journal/internal/vault"
)

// Photos. An upload is the raw file as the request body (no multipart: nothing
// is ever spooled to a temporary file), with the ids in the query string. The
// server decides what the file is from its content; the name and the type the
// browser sent are never looked at, stored or logged.

const (
	// MaxUploadBytes is the largest file accepted. A 40 megapixel photo from a phone is 20-30 MB.
	MaxUploadBytes = 64 << 20
	// Photo files held in memory by requests, and the decoding of one photo,
	// have separate limits: an upload that holds its file never waits for
	// memory that other waiting uploads hold.
	filesMemory  = 320 << 20
	decodeMemory = 576 << 20

	uploadReadTime  = 2 * time.Minute
	uploadWriteTime = 30 * time.Second
	downloadTime    = 30 * time.Second
	// removalBatch is how many files of deleted photos one pass removes.
	removalBatch = 200
)

const (
	codeNoLength      = "length_required"
	codeUnsupported   = "unsupported_image"
	codeAnimated      = "animated_image"
	codeCorrupt       = "corrupt_image"
	codeImageTooBig   = "image_too_big"
	codePhotoMissing  = "photo_file_missing"
	codePhotoDamaged  = "photo_file_damaged"
	codeDraftGone     = "draft_gone"
	codeDraftPhotos   = "draft_has_photos"
	codePhotoIDTaken  = "photo_id_taken"
	codePhotosDamaged = "photos_damaged"
	codeStrayPhotos   = "stray_photos"
	photoFormatsHelp  = "Only " + media.AllowedFormats + " photos can be added."
	photoDeletedAlert = "photo files could not be removed"
)

// mediaJSON is what the browser learns about a photo. The location itself is
// kept in the database but never sent: the app only shows that there is one.
type mediaJSON struct {
	ID          string  `json:"id"`
	EntryID     *string `json:"entry_id"`
	DraftID     *string `json:"draft_id"`
	Mime        string  `json:"mime"`
	Width       int     `json:"width"`
	Height      int     `json:"height"`
	Size        int64   `json:"size"`
	TakenLocal  *string `json:"taken_local"` // the camera's local wall-clock time
	HasLocation bool    `json:"has_location"`
	CreatedAt   string  `json:"created_at"`
	TakenOffset *int    `json:"taken_tz_offset_min"`
}

func toJSON(m store.Media) mediaJSON {
	j := mediaJSON{ID: m.ID, EntryID: m.EntryID, DraftID: m.DraftID, Mime: m.Mime, Width: m.Width, Height: m.Height,
		Size: m.Original.Size, HasLocation: m.HasLocation, CreatedAt: m.CreatedAt, TakenOffset: m.TakenOffsetMin}
	if m.TakenAt != nil {
		if t, err := time.Parse(timeLayout, *m.TakenAt); err == nil {
			if m.TakenOffsetMin != nil {
				t = t.Add(time.Duration(*m.TakenOffsetMin) * time.Minute)
			}
			local := t.Format("2006-01-02T15:04:05")
			j.TakenLocal = &local
		}
	}
	return j
}

const timeLayout = "2006-01-02T15:04:05.000Z"

type duplicateJSON struct {
	ID      string  `json:"id"`
	EntryID *string `json:"entry_id"`
	DraftID *string `json:"draft_id"`
	Exact   bool    `json:"exact"`
}

// withFiles is withStore for requests that read or write photo files.
func (s *Server) withFiles(h func(w http.ResponseWriter, r *http.Request, st *store.Store, kw media.KeyWrapper)) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		ctx, st, kw, release, err := s.vault.AcquireFiles(r.Context())
		if errors.Is(err, vault.ErrBusy) {
			writeError(w, http.StatusLocked, codeBusy, "the journal is busy locking or encrypting; try again in a moment")
			return
		}
		if err != nil {
			s.writeVaultError(w, err)
			return
		}
		defer release()
		if r.Method != http.MethodGet {
			s.vault.Touch()
		}
		// Locking cancels ctx; a transfer in progress must stop at once, not at its deadline.
		rc := http.NewResponseController(w)
		stop := context.AfterFunc(ctx, func() {
			rc.SetReadDeadline(time.Now())
			rc.SetWriteDeadline(time.Now())
		})
		defer stop()
		h(w, r.WithContext(ctx), st, kw)
	}
}

func (s *Server) mediaRoutes(mux *http.ServeMux) {
	mux.HandleFunc("POST /api/media", s.uploadMedia)
	mux.HandleFunc("GET /api/media", s.withStore(s.listMedia))
	mux.HandleFunc("GET /api/media/{id}", s.withFiles(s.serveMedia(media.KindOriginal)))
	mux.HandleFunc("GET /api/media/{id}/screen", s.withFiles(s.serveMedia(media.KindScreen)))
	mux.HandleFunc("GET /api/media/{id}/thumb", s.withFiles(s.serveMedia(media.KindThumb)))
	mux.HandleFunc("DELETE /api/media/{id}", s.withStore(s.deleteMedia))
	mux.HandleFunc("DELETE /api/media/{id}/location", s.withStore(s.clearLocation))
}

func (s *Server) listMedia(w http.ResponseWriter, r *http.Request, st *store.Store) {
	q := r.URL.Query()
	of := store.MediaOf{EntryID: q.Get("entry_id"), DraftID: q.Get("draft_id")}
	if (of.EntryID == "") == (of.DraftID == "") {
		writeError(w, http.StatusBadRequest, codeInvalid, "give entry_id or draft_id")
		return
	}
	list, err := st.ListMedia(r.Context(), of)
	if err != nil {
		s.writeStoreError(w, err)
		return
	}
	out := make([]mediaJSON, len(list))
	for i, m := range list {
		out[i] = toJSON(m)
	}
	writeJSON(w, http.StatusOK, map[string]any{"photos": out})
}

func (s *Server) uploadMedia(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	id, entryID, draftID := q.Get("id"), q.Get("entry_id"), q.Get("draft_id")
	if (entryID == "") == (draftID == "") || id == "" {
		writeError(w, http.StatusBadRequest, codeInvalid, "give id and one of entry_id or draft_id")
		return
	}
	if r.ContentLength < 0 {
		writeError(w, http.StatusLengthRequired, codeNoLength, "the upload must say how long it is")
		return
	}
	if r.ContentLength > MaxUploadBytes {
		writeError(w, http.StatusRequestEntityTooLarge, codeTooLarge, fmt.Sprintf("the file is larger than %d MB", MaxUploadBytes>>20))
		return
	}
	ctx := r.Context()
	// Refuse at once if the journal is locked, instead of after reading 30 MB.
	if _, _, _, release, err := s.vault.AcquireFiles(ctx); err != nil {
		s.writeVaultError(w, err)
		return
	} else {
		release()
	}
	rc := http.NewResponseController(w)
	rc.SetReadDeadline(time.Now().Add(uploadReadTime))
	rc.SetWriteDeadline(time.Now().Add(uploadReadTime + uploadWriteTime))

	// The body is read into memory before the journal is touched: a slow
	// upload must not hold a lease that would delay locking, and the file never
	// reaches the disk until it is checked (and encrypted, if the journal is).
	freeBody, err := s.mem.Acquire(ctx, 2*r.ContentLength) // the file and its cleaned copy
	if err != nil {
		s.writeMediaError(w, err)
		return
	}
	defer freeBody()
	data := make([]byte, r.ContentLength)
	if _, err := io.ReadFull(r.Body, data); err != nil {
		var tooLarge *http.MaxBytesError
		if errors.As(err, &tooLarge) {
			writeError(w, http.StatusRequestEntityTooLarge, codeTooLarge, "the file is larger than it said")
		} else {
			writeError(w, http.StatusBadRequest, codeInvalid, "the upload ended before the whole file arrived")
		}
		return
	}
	if n, _ := r.Body.Read(make([]byte, 1)); n > 0 {
		writeError(w, http.StatusBadRequest, codeInvalid, "the upload is longer than it said")
		return
	}
	// Beyond here the work is done holding a lease.
	s.withFiles(func(w http.ResponseWriter, r *http.Request, st *store.Store, kw media.KeyWrapper) {
		s.addPhoto(w, r, st, kw, id, entryID, draftID, data)
	})(w, r)
}

func (s *Server) addPhoto(w http.ResponseWriter, r *http.Request, st *store.Store, kw media.KeyWrapper, id, entryID, draftID string, data []byte) {
	ctx := r.Context()
	p, err := s.proc.Process(ctx, data)
	if err != nil {
		s.writeMediaError(w, err)
		return
	}
	if old, err := st.GetMedia(ctx, id); err == nil {
		// A retry of an upload that did succeed. Same photo: say so. Else the id is taken.
		if old.Original.SHA256 == p.SHA256 {
			writeJSON(w, http.StatusOK, map[string]any{"photo": toJSON(old), "duplicates": []duplicateJSON{}})
			return
		}
		writeError(w, http.StatusConflict, codePhotoIDTaken, "this id was used for another photo")
		return
	} else if !errors.Is(err, store.ErrNotFound) {
		s.writeStoreError(w, err)
		return
	}
	dups, err := st.FindDuplicates(ctx, p.SHA256, p.PHash, media.NearDistance)
	if err != nil {
		s.writeStoreError(w, err)
		return
	}

	files := []struct {
		kind media.Kind
		dir  string
		data []byte
	}{
		{media.KindOriginal, media.MediaDir, p.Data},
		{media.KindScreen, media.ThumbsDir, p.Screen},
		{media.KindThumb, media.ThumbsDir, p.Thumb},
	}
	var refs [3]media.Ref
	var reserved []media.NameRef
	cleanup := func() {
		s.files.RemoveRefs(reserved) // works even if the journal has locked by now
		for _, r := range reserved {
			s.files.Forget(r.Name)
		}
		s.removeDeleted(ctx, st)
	}
	for _, f := range files {
		name, err := s.files.Reserve()
		if err != nil {
			cleanup()
			s.writeMediaError(w, err)
			return
		}
		reserved = append(reserved, media.NameRef{Dir: f.dir, Name: name})
	}
	if err := st.ReserveFiles(ctx, reserved); err != nil {
		cleanup()
		s.writeStoreError(w, err)
		return
	}
	for i, f := range files {
		if refs[i], err = s.files.Put(f.kind, id, reserved[i].Name, f.data, kw); err != nil {
			cleanup()
			s.writeMediaError(w, err)
			return
		}
	}
	// Files are durable before the row that names them exists.
	if err := s.files.SyncDirs(); err != nil {
		cleanup()
		s.writeMediaError(w, err)
		return
	}
	nm := store.NewMedia{Media: store.Media{ID: id, Mime: p.Mime, Width: p.Width, Height: p.Height,
		Original: refs[0], Screen: refs[1], Thumb: refs[2], PHash: media.FormatHash(p.PHash)}, Lat: p.Lat, Lon: p.Lon}
	if entryID != "" {
		nm.EntryID = &entryID
	} else {
		nm.DraftID = &draftID
	}
	if p.TakenAt != nil {
		// Stored as a true UTC instant when the offset is known, else as the wall-clock time.
		at := *p.TakenAt
		if p.OffsetMin != nil {
			at = at.Add(-time.Duration(*p.OffsetMin) * time.Minute)
		}
		t := at.UTC().Format(timeLayout)
		nm.TakenAt, nm.TakenOffsetMin = &t, p.OffsetMin
	}
	m, err := st.AddMedia(ctx, nm)
	if err != nil {
		cleanup()
		s.writePhotoStoreError(w, err)
		return
	}
	for _, r := range reserved {
		s.files.Forget(r.Name)
	}
	var out []duplicateJSON
	for _, d := range dups {
		out = append(out, duplicateJSON{ID: d.ID, EntryID: d.EntryID, DraftID: d.DraftID, Exact: d.Exact})
	}
	if out == nil {
		out = []duplicateJSON{}
	}
	writeJSON(w, http.StatusCreated, map[string]any{"photo": toJSON(m), "duplicates": out})
}

// serveMedia sends one file of a photo. The whole file is read, decrypted and
// authenticated in memory before the first byte goes out, so a damaged file
// gives a clean error and never a partly good image.
func (s *Server) serveMedia(kind media.Kind) func(http.ResponseWriter, *http.Request, *store.Store, media.KeyWrapper) {
	return func(w http.ResponseWriter, r *http.Request, st *store.Store, kw media.KeyWrapper) {
		ctx := r.Context()
		id := r.PathValue("id")
		m, err := st.GetMedia(ctx, id)
		if err != nil {
			s.writeStoreError(w, err)
			return
		}
		ref, contentType := m.Original, m.Mime
		switch kind {
		case media.KindScreen:
			ref, contentType = m.Screen, media.MimeJPEG
		case media.KindThumb:
			ref, contentType = m.Thumb, media.MimeJPEG
		}
		free, err := s.mem.Acquire(ctx, ref.Size+(1<<20))
		if err != nil {
			s.writeMediaError(w, err)
			return
		}
		defer free()
		data, err := s.files.Read(kind, id, ref, kw)
		if err != nil {
			s.writeMediaError(w, err)
			return
		}
		h := w.Header()
		h.Set("Content-Type", contentType)
		h.Set("Content-Length", strconv.Itoa(len(data)))
		h.Set("Content-Disposition", "inline")
		h.Set("Content-Security-Policy", "default-src 'none'; sandbox")
		h.Set("Cache-Control", "no-store")
		http.NewResponseController(w).SetWriteDeadline(time.Now().Add(downloadTime))
		w.Write(data)
		media.Wipe(data)
	}
}

func (s *Server) deleteMedia(w http.ResponseWriter, r *http.Request, st *store.Store) {
	if err := st.DeleteMedia(r.Context(), r.PathValue("id")); err != nil {
		s.writeStoreError(w, err)
		return
	}
	s.removeDeleted(r.Context(), st)
	w.WriteHeader(http.StatusNoContent)
}

func (s *Server) clearLocation(w http.ResponseWriter, r *http.Request, st *store.Store) {
	if err := st.ClearLocation(r.Context(), r.PathValue("id")); err != nil {
		s.writeStoreError(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// removeDeleted deletes the files of photos whose rows are gone. The row is
// deleted first and the list of files in the same transaction, so a crash in
// between leaves a list, not a stray file. Failures are retried at the next
// start and are not the client's business.
func (s *Server) removeDeleted(ctx context.Context, st *store.Store) {
	removeDeleted(context.WithoutCancel(ctx), st, s.files, s.log)
}

func removeDeleted(ctx context.Context, st *store.Store, files *media.Files, log *slog.Logger) {
	for {
		list, err := st.PendingRemovals(ctx, removalBatch)
		if err != nil || len(list) == 0 {
			return
		}
		var done []int64
		for _, r := range list {
			if files.Busy(r.Name) { // an upload is still writing it
				continue
			}
			// An upload may have finished since the list was read. It gives up the
			// name only after its photo is recorded, so this look is reliable.
			used, err := st.FileInUse(ctx, r.Name)
			if err != nil {
				return
			}
			if used {
				done = append(done, r.Seq)
				continue
			}
			if err := files.Remove(r.Dir, r.Name); err != nil {
				log.Warn(photoDeletedAlert+"; will retry at the next start", "error_type", fmt.Sprintf("%T", err))
				continue
			}
			done = append(done, r.Seq)
		}
		if len(done) > 0 {
			files.SyncDirs()
			if err := st.ForgetRemovals(ctx, done); err != nil {
				return
			}
		}
		if len(done) < len(list) {
			return
		}
	}
}

// PhotoCleanup is for the vault to run each time a journal is opened, before
// any request is let in. It deletes the files the database lists for removal:
// those of deleted photos and of uploads that a crash cut off. Any other file
// in the photo folders that no photo refers to is left alone and reported.
func PhotoCleanup(files *media.Files, log *slog.Logger) func(context.Context, *store.Store) string {
	return func(ctx context.Context, st *store.Store) string {
		removeDeleted(ctx, st, files, log)
		known, err := st.MediaFiles(ctx)
		if err != nil {
			log.Warn("photo folder not checked", "error_type", fmt.Sprintf("%T", err))
			return ""
		}
		n, err := files.Strays(known)
		if err != nil {
			log.Warn("photo folder not checked", "error_type", fmt.Sprintf("%T", err))
			return ""
		}
		if n > 0 {
			log.Warn("photo folders hold unexpected files; left alone", "count", n)
			return fmt.Sprintf("The photo folders hold files that are not part of this journal (%d). They were left alone. If you put back an older copy of the database, they may be newer photos.", n)
		}
		return ""
	}
}

func (s *Server) writePhotoStoreError(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, store.ErrDraftGone):
		writeError(w, http.StatusNotFound, codeDraftGone, "the draft no longer exists; it may have been published")
	default:
		s.writeStoreError(w, err)
	}
}

// writeMediaError never includes the underlying error: it could name a file.
func (s *Server) writeMediaError(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, media.ErrUnsupported):
		writeError(w, http.StatusUnsupportedMediaType, codeUnsupported, "This file is not a supported photo. "+photoFormatsHelp)
	case errors.Is(err, media.ErrAnimated):
		writeError(w, http.StatusUnsupportedMediaType, codeAnimated, "Animated images are not supported. "+photoFormatsHelp)
	case errors.Is(err, media.ErrCorrupt):
		writeError(w, http.StatusUnprocessableEntity, codeCorrupt, "This photo is damaged or cut short, so it was not added.")
	case errors.Is(err, media.ErrTooBig):
		writeError(w, http.StatusRequestEntityTooLarge, codeImageTooBig, "This photo is too large to process.")
	case errors.Is(err, media.ErrMissing):
		writeError(w, http.StatusNotFound, codePhotoMissing, "The file for this photo is missing from the data folder.")
	case errors.Is(err, media.ErrDamaged):
		writeError(w, http.StatusInternalServerError, codePhotoDamaged, "The file for this photo is damaged or has been changed, so it was not shown.")
	case errors.Is(err, context.Canceled), errors.Is(err, context.DeadlineExceeded):
		writeError(w, http.StatusServiceUnavailable, codeBusy, "the request was interrupted")
	default:
		s.log.Error("photo error", "type", fmt.Sprintf("%T", err))
		writeError(w, http.StatusInternalServerError, codeInternal, "internal error")
	}
}
