package api

import (
	"io/fs"
	"net/http"
	"path"
	"strings"
)

// A strict policy: everything comes from this origin, nothing is inline, and
// the page cannot be framed.
const contentSecurityPolicy = "default-src 'none'; script-src 'self'; style-src 'self'; " +
	"img-src 'self' blob:; font-src 'self'; connect-src 'self'; manifest-src 'self'; " +
	"base-uri 'none'; form-action 'self'; frame-ancestors 'none'; object-src 'none'"

// uiHandler serves files from the UI, and index.html for any other path so the
// client-side router can handle it.
func (s *Server) uiHandler() http.Handler {
	files := http.FileServerFS(s.ui)
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h := w.Header()
		h.Set("Content-Security-Policy", contentSecurityPolicy)
		h.Set("X-Frame-Options", "DENY")
		h.Set("Cross-Origin-Opener-Policy", "same-origin")

		name := strings.TrimPrefix(path.Clean(r.URL.Path), "/")
		if name == "" {
			name = "."
		}
		if info, err := fs.Stat(s.ui, name); err != nil || info.IsDir() && name != "." {
			if path.Ext(name) != "" {
				// A missing asset must not turn into an HTML page.
				writeError(w, http.StatusNotFound, codeNotFound, "not found")
				return
			}
			// A client-side route: serve the app shell.
			r2 := r.Clone(r.Context())
			r2.URL.Path = "/"
			h.Set("Cache-Control", "no-cache")
			files.ServeHTTP(w, r2)
			return
		}
		if strings.HasPrefix(name, "assets/") {
			// Vite puts a content hash in these names.
			h.Set("Cache-Control", "public, max-age=31536000, immutable")
		} else {
			h.Set("Cache-Control", "no-cache")
		}
		files.ServeHTTP(w, r)
	})
}
