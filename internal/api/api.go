// Package api serves the JSON API and the embedded UI.
package api

import (
	"errors"
	"io/fs"
	"log/slog"
	"net/http"
	"strconv"

	"github.com/priyan-ssh/ai-journal/internal/media"
	"github.com/priyan-ssh/ai-journal/internal/store"
	"github.com/priyan-ssh/ai-journal/internal/vault"
)

type Options struct {
	// Port is the port the server listens on; it decides which Host and Origin
	// values are accepted.
	Port int
	// UI is the built web app. Requests that match no file get its index.html.
	UI     fs.FS
	Logger *slog.Logger
	// Vault decides whether the journal is open. The server owns no database.
	Vault *vault.Manager
	// Files holds the photos; by default the media and thumbs folders of the vault's data folder.
	Files *media.Files
}

type Server struct {
	log     *slog.Logger
	ui      fs.FS
	hosts   map[string]struct{}
	origins map[string]struct{}
	vault   *vault.Manager
	files   *media.Files
	mem     *media.Budget
	proc    *media.Processor
	handler http.Handler
}

func New(o Options) *Server {
	s := &Server{
		log:     o.Logger,
		ui:      o.UI,
		vault:   o.Vault,
		files:   o.Files,
		hosts:   map[string]struct{}{},
		origins: map[string]struct{}{},
	}
	if s.files == nil {
		s.files = media.NewFiles(o.Vault.Dir())
	}
	s.mem = media.NewBudget(filesMemory)
	s.proc = media.NewProcessor(media.NewBudget(decodeMemory))
	for _, name := range []string{"127.0.0.1", "localhost"} {
		host := name + ":" + strconv.Itoa(o.Port)
		s.hosts[host] = struct{}{}
		s.origins["http://"+host] = struct{}{}
	}

	mux := http.NewServeMux()
	mux.HandleFunc("GET /api/health", s.health)
	s.vaultRoutes(mux)
	mux.HandleFunc("POST /api/entries", s.withStore(s.createEntry))
	mux.HandleFunc("GET /api/entries", s.withStore(s.listEntries))
	mux.HandleFunc("GET /api/entries/{id}", s.withStore(s.getEntry))
	mux.HandleFunc("PUT /api/entries/{id}", s.withStore(s.updateEntry))
	mux.HandleFunc("DELETE /api/entries/{id}", s.withStore(s.deleteEntry))
	mux.HandleFunc("GET /api/drafts", s.withStore(s.listDrafts))
	mux.HandleFunc("GET /api/drafts/{id}", s.withStore(s.getDraft))
	mux.HandleFunc("PUT /api/drafts/{id}", s.withStore(s.putDraft))
	mux.HandleFunc("DELETE /api/drafts/{id}", s.withStore(s.deleteDraft))
	mux.HandleFunc("POST /api/drafts/{id}/publish", s.withStore(s.publishDraft))
	s.mediaRoutes(mux)
	mux.HandleFunc("POST /api/mood", s.withStore(s.createMood))
	mux.HandleFunc("GET /api/mood", s.withStore(s.listMoods))
	mux.HandleFunc("GET /api/mood/{id}", s.withStore(s.getMood))
	mux.HandleFunc("PUT /api/mood/{id}", s.withStore(s.updateMood))
	mux.HandleFunc("DELETE /api/mood/{id}", s.withStore(s.deleteMood))
	// Without this, unknown API paths would fall through to the UI.
	mux.HandleFunc("/api/", func(w http.ResponseWriter, r *http.Request) {
		writeError(w, http.StatusNotFound, codeNotFound, "no such endpoint")
	})
	mux.Handle("/", s.uiHandler())

	s.handler = s.logRequests(s.recoverPanics(s.guard(mux)))
	return s
}

func (s *Server) Handler() http.Handler { return s.handler }

type storeHandler func(w http.ResponseWriter, r *http.Request, st *store.Store)

func (s *Server) withStore(h storeHandler) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		ctx, st, release, err := s.vault.Acquire(r.Context())
		if errors.Is(err, vault.ErrBusy) {
			// Locking or encrypting: the owner is not at fault, and it passes.
			writeError(w, http.StatusLocked, codeBusy, "the journal is busy locking or encrypting; try again in a moment")
			return
		}
		if err != nil {
			s.writeVaultError(w, err)
			return
		}
		defer release()
		// Writing is real use; reading may be a background refresh. The UI
		// reports its own activity (see the activity endpoint).
		if r.Method != http.MethodGet {
			s.vault.Touch()
		}
		h(w, r.WithContext(ctx), st)
	}
}

func (s *Server) health(w http.ResponseWriter, r *http.Request) {
	state := s.vault.Status().State
	writeJSON(w, http.StatusOK, map[string]any{
		"status": "ok",
		"locked": state != vault.StateOpen,
		"state":  state,
	})
}
