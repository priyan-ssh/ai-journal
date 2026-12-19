// Package api serves the JSON API and the embedded UI.
package api

import (
	"io/fs"
	"log/slog"
	"net/http"
	"strconv"
	"sync/atomic"

	"github.com/priyan-ssh/ai-journal/internal/store"
)

type Options struct {
	// Port is the port the server listens on; it decides which Host and Origin
	// values are accepted.
	Port int
	// UI is the built web app. Requests that match no file get its index.html.
	UI     fs.FS
	Logger *slog.Logger
}

type Server struct {
	log     *slog.Logger
	ui      fs.FS
	hosts   map[string]struct{}
	origins map[string]struct{}
	// store is nil while the journal is locked or not yet open.
	store   atomic.Pointer[store.Store]
	handler http.Handler
}

func New(o Options) *Server {
	s := &Server{
		log:     o.Logger,
		ui:      o.UI,
		hosts:   map[string]struct{}{},
		origins: map[string]struct{}{},
	}
	for _, name := range []string{"127.0.0.1", "localhost"} {
		host := name + ":" + strconv.Itoa(o.Port)
		s.hosts[host] = struct{}{}
		s.origins["http://"+host] = struct{}{}
	}

	mux := http.NewServeMux()
	mux.HandleFunc("GET /api/health", s.health)
	mux.HandleFunc("POST /api/entries", s.withStore(s.createEntry))
	mux.HandleFunc("GET /api/entries", s.withStore(s.listEntries))
	mux.HandleFunc("GET /api/entries/{id}", s.withStore(s.getEntry))
	mux.HandleFunc("PUT /api/entries/{id}", s.withStore(s.updateEntry))
	mux.HandleFunc("DELETE /api/entries/{id}", s.withStore(s.deleteEntry))
	// Without this, unknown API paths would fall through to the UI.
	mux.HandleFunc("/api/", func(w http.ResponseWriter, r *http.Request) {
		writeError(w, http.StatusNotFound, codeNotFound, "no such endpoint")
	})
	mux.Handle("/", s.uiHandler())

	s.handler = s.logRequests(s.recoverPanics(s.guard(mux)))
	return s
}

// SetStore makes the journal available. Pass nil to make it unavailable, as
// when it is locked; API calls that need it then answer 423.
func (s *Server) SetStore(st *store.Store) { s.store.Store(st) }

func (s *Server) Handler() http.Handler { return s.handler }

type storeHandler func(w http.ResponseWriter, r *http.Request, st *store.Store)

func (s *Server) withStore(h storeHandler) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		st := s.store.Load()
		if st == nil {
			writeError(w, http.StatusLocked, codeLocked, "the journal is locked")
			return
		}
		h(w, r, st)
	}
}

func (s *Server) health(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, map[string]any{
		"status": "ok",
		"locked": s.store.Load() == nil,
	})
}
