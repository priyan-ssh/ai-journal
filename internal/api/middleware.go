package api

import (
	"fmt"
	"log/slog"
	"mime"
	"net/http"
	"runtime/debug"
	"strings"
	"time"
)

// RequestHeader must be present, with this value, on every state-changing API
// request. A cross-site form or simple fetch cannot add a custom header.
const (
	RequestHeader      = "X-AI-Journal"
	RequestHeaderValue = "1"
)

const maxBodyBytes = 2 << 20

// uploadPath is the one route whose body is not JSON: a photo, as raw bytes.
const uploadPath = "/api/media"

// A browser tab on any website can send requests to 127.0.0.1, so every request
// is checked: Host (against DNS rebinding), Origin and Sec-Fetch-Site (against
// cross-site requests), and a custom header on writes. No CORS headers are ever
// sent, so no other origin can read a response.
func (s *Server) guard(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h := w.Header()
		h.Set("X-Content-Type-Options", "nosniff")
		h.Set("Referrer-Policy", "no-referrer")
		h.Set("Cross-Origin-Resource-Policy", "same-origin")
		if strings.HasPrefix(r.URL.Path, "/api/") {
			h.Set("Cache-Control", "no-store")
		}

		if _, ok := s.hosts[strings.ToLower(r.Host)]; !ok {
			writeError(w, http.StatusForbidden, codeBadHost, "host not allowed")
			return
		}
		if origin := r.Header.Get("Origin"); origin != "" {
			if _, ok := s.origins[strings.ToLower(origin)]; !ok {
				writeError(w, http.StatusForbidden, codeBadOrigin, "origin not allowed")
				return
			}
		}
		switch r.Header.Get("Sec-Fetch-Site") {
		case "", "same-origin", "none":
		default:
			writeError(w, http.StatusForbidden, codeCrossSite, "cross-site requests are not allowed")
			return
		}

		switch r.Method {
		case http.MethodGet, http.MethodHead:
		case http.MethodPost, http.MethodPut, http.MethodPatch, http.MethodDelete:
			if !strings.HasPrefix(r.URL.Path, "/api/") {
				writeError(w, http.StatusMethodNotAllowed, codeMethod, "method not allowed")
				return
			}
			if r.Header.Get(RequestHeader) != RequestHeaderValue {
				writeError(w, http.StatusForbidden, codeMissingHeader, "missing "+RequestHeader+" header")
				return
			}
			if r.Method != http.MethodDelete {
				want := "application/json"
				if isUpload(r) {
					want = "application/octet-stream"
				}
				mt, _, err := mime.ParseMediaType(r.Header.Get("Content-Type"))
				if err != nil || mt != want {
					writeError(w, http.StatusUnsupportedMediaType, codeUnsupportedType, "content type must be "+want)
					return
				}
			}
		default: // includes OPTIONS: there is no CORS preflight to answer
			writeError(w, http.StatusMethodNotAllowed, codeMethod, "method not allowed")
			return
		}

		limit := int64(maxBodyBytes)
		if isUpload(r) {
			limit = MaxUploadBytes
		}
		r.Body = http.MaxBytesReader(w, r.Body, limit)
		next.ServeHTTP(w, r)
	})
}

func isUpload(r *http.Request) bool { return r.Method == http.MethodPost && r.URL.Path == uploadPath }

// recoverPanics turns a panic into a 500. Only the type of the panic value is
// logged, because the value itself could contain journal text.
func (s *Server) recoverPanics(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		defer func() {
			v := recover()
			if v == nil {
				return
			}
			if v == http.ErrAbortHandler {
				panic(v)
			}
			s.log.Error("panic in handler", "type", fmt.Sprintf("%T", v), "stack", string(debug.Stack()))
			if sw, ok := w.(*statusWriter); !ok || sw.status == 0 {
				writeError(w, http.StatusInternalServerError, codeInternal, "internal error")
			}
		}()
		next.ServeHTTP(w, r)
	})
}

// logRequests logs the method, the matched route pattern, the status and the
// duration. Paths and query strings are left out: they can carry ids and search
// text.
func (s *Server) logRequests(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		start := time.Now()
		sw := &statusWriter{ResponseWriter: w}
		next.ServeHTTP(sw, r)

		route := r.Pattern
		if route == "" {
			route = "-"
		}
		level := slog.LevelInfo
		if r.Pattern == "GET /api/health" && sw.status < 400 {
			level = slog.LevelDebug
		}
		s.log.Log(r.Context(), level, "request",
			"method", r.Method, "route", route, "status", sw.status, "ms", time.Since(start).Milliseconds())
	})
}

type statusWriter struct {
	http.ResponseWriter
	status int
}

func (w *statusWriter) WriteHeader(code int) {
	if w.status == 0 {
		w.status = code
	}
	w.ResponseWriter.WriteHeader(code)
}

func (w *statusWriter) Write(b []byte) (int, error) {
	if w.status == 0 {
		w.status = http.StatusOK
	}
	return w.ResponseWriter.Write(b)
}

func (w *statusWriter) Unwrap() http.ResponseWriter { return w.ResponseWriter }
