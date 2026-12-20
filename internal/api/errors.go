package api

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"

	"github.com/priyan-ssh/ai-journal/internal/sqlite"
	"github.com/priyan-ssh/ai-journal/internal/store"
)

// Error codes are part of the API: the UI switches on them, so do not rename.
const (
	codeBadHost         = "bad_host"
	codeBadOrigin       = "bad_origin"
	codeCrossSite       = "cross_site"
	codeMissingHeader   = "missing_header"
	codeUnsupportedType = "unsupported_media_type"
	codeTooLarge        = "payload_too_large"
	codeInvalid         = "invalid_request"
	codeNotFound        = "not_found"
	codeConflict        = "conflict"
	codeDraftTaken      = "draft_taken"
	codeStaleDraft      = "stale_draft"
	codeEntryGone       = "entry_gone"
	codeLocked          = "locked"
	codeNeedsSetup      = "needs_setup"
	codeVaultProblem    = "vault_problem"
	codeBusy            = "busy"
	codeWrongState      = "wrong_state"
	codeBadCredentials  = "invalid_credentials"
	codeKeyMismatch     = "key_mismatch"
	codeThrottled       = "too_many_attempts"
	codePassphraseShort = "passphrase_too_short"
	codeBadRecoveryKey  = "invalid_recovery_key"
	codeNoPending       = "setup_expired"
	codeConfirmMismatch = "confirm_mismatch"
	codeNoSpace         = "no_space"
	codeMethod          = "method_not_allowed"
	codeInternal        = "internal"
)

type errorBody struct {
	Error struct {
		Code    string `json:"code"`
		Message string `json:"message"`
	} `json:"error"`
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	json.NewEncoder(w).Encode(v)
}

func writeError(w http.ResponseWriter, status int, code, message string) {
	var b errorBody
	b.Error.Code = code
	b.Error.Message = message
	writeJSON(w, status, b)
}

// writeStoreError maps store errors to responses. Anything unexpected becomes
// a generic 500: the real error may quote SQL or journal text, so it is not
// sent or logged, only its type and SQLite result code.
func (s *Server) writeStoreError(w http.ResponseWriter, err error) {
	var invalid store.InvalidError
	switch {
	case errors.As(err, &invalid):
		writeError(w, http.StatusBadRequest, codeInvalid, invalid.Error())
	case errors.Is(err, store.ErrNotFound):
		writeError(w, http.StatusNotFound, codeNotFound, "not found: it does not exist, or was already deleted")
	case errors.Is(err, store.ErrEntryGone):
		writeError(w, http.StatusNotFound, codeEntryGone, "the entry no longer exists")
	case errors.Is(err, store.ErrDraftHasPhotos):
		writeError(w, http.StatusConflict, codeDraftPhotos, "this draft has photos; discarding it deletes them too")
	case errors.Is(err, store.ErrDraftTaken):
		writeError(w, http.StatusConflict, codeDraftTaken, "this draft is being edited somewhere else")
	case errors.Is(err, store.ErrStale):
		writeError(w, http.StatusConflict, codeStaleDraft, "a newer save of this draft already exists")
	case errors.Is(err, store.ErrConflict):
		writeError(w, http.StatusConflict, codeConflict, "the entry was changed since it was loaded")
	default:
		code, _ := sqlite.ErrorCode(err)
		s.log.Error("store error", "type", fmt.Sprintf("%T", err), "sqlite_code", code)
		writeError(w, http.StatusInternalServerError, codeInternal, "internal error")
	}
}
