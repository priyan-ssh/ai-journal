package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"time"
	"unicode/utf16"
	"unicode/utf8"

	"github.com/priyan-ssh/ai-journal/internal/store"
	"github.com/priyan-ssh/ai-journal/internal/vault"
)

func (s *Server) vaultRoutes(mux *http.ServeMux) {
	mux.HandleFunc("GET /api/vault/status", s.vaultStatus)
	mux.HandleFunc("POST /api/vault/setup", s.vaultSetup)
	mux.HandleFunc("POST /api/vault/encrypt", s.vaultEncrypt)
	mux.HandleFunc("POST /api/vault/unlock", s.vaultUnlock)
	mux.HandleFunc("POST /api/vault/lock", s.vaultLock)
	mux.HandleFunc("POST /api/vault/passphrase", s.vaultPassphrase)
	mux.HandleFunc("POST /api/vault/activity", s.vaultActivity)
}

// secret is a JSON string kept as bytes, so it can be wiped. encoding/json
// would otherwise turn it into a Go string, which cannot be.
//
// UnmarshalJSON gets a slice of the request body, which the handler wipes,
// and copies out of it only the unescaped text. What Go cannot wipe: the
// net/http read buffers, and the copy the kernel and the browser made.
type secret []byte

func (s *secret) UnmarshalJSON(b []byte) error {
	if len(b) < 2 || b[0] != '"' || b[len(b)-1] != '"' {
		return errors.New("not a string")
	}
	in := b[1 : len(b)-1]
	out := make([]byte, 0, len(in))
	for i := 0; i < len(in); i++ {
		if in[i] != '\\' {
			out = append(out, in[i])
			continue
		}
		i++
		if i >= len(in) {
			return errors.New("bad escape")
		}
		switch in[i] {
		case '"', '\\', '/':
			out = append(out, in[i])
		case 'b':
			out = append(out, '\b')
		case 'f':
			out = append(out, '\f')
		case 'n':
			out = append(out, '\n')
		case 'r':
			out = append(out, '\r')
		case 't':
			out = append(out, '\t')
		case 'u':
			r, ok := hex4(in, i+1)
			if !ok {
				return errors.New("bad escape")
			}
			i += 4
			if utf16.IsSurrogate(r) {
				// A pair of \u escapes is one character; a lone half is not text.
				if i+6 >= len(in) || in[i+1] != '\\' || in[i+2] != 'u' {
					return errors.New("lone surrogate")
				}
				r2, ok := hex4(in, i+3)
				if !ok {
					return errors.New("bad escape")
				}
				if r = utf16.DecodeRune(r, r2); r == utf8.RuneError {
					return errors.New("lone surrogate")
				}
				i += 6
			}
			out = utf8.AppendRune(out, r)
		default:
			return errors.New("bad escape")
		}
	}
	*s = out
	return nil
}

func hex4(b []byte, i int) (rune, bool) {
	if i+4 > len(b) {
		return 0, false
	}
	var r rune
	for _, c := range b[i : i+4] {
		switch {
		case c >= '0' && c <= '9':
			c -= '0'
		case c >= 'a' && c <= 'f':
			c = c - 'a' + 10
		case c >= 'A' && c <= 'F':
			c = c - 'A' + 10
		default:
			return 0, false
		}
		r = r<<4 | rune(c)
	}
	return r, true
}

type vaultRequest struct {
	Mode              string   `json:"mode"`
	Passphrase        secret   `json:"passphrase"`
	RecoveryKey       secret   `json:"recovery_key"`
	CurrentPassphrase secret   `json:"current_passphrase"`
	NewPassphrase     secret   `json:"new_passphrase"`
	Token             string   `json:"token"`
	Groups            []secret `json:"groups"`
}

func (r *vaultRequest) wipe() {
	for _, b := range [][]byte{r.Passphrase, r.RecoveryKey, r.CurrentPassphrase, r.NewPassphrase} {
		for i := range b {
			b[i] = 0
		}
	}
	for _, g := range r.Groups {
		for i := range g {
			g[i] = 0
		}
	}
}

const maxVaultBody = 16 << 10

// readVaultRequest reads the body as bytes and wipes it when the handler is
// done. The returned func must be deferred.
func readVaultRequest(w http.ResponseWriter, r *http.Request) (*vaultRequest, func(), bool) {
	body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, maxVaultBody))
	done := func() {
		for i := range body {
			body[i] = 0
		}
	}
	var req vaultRequest
	if err == nil {
		err = json.Unmarshal(body, &req)
	}
	if err != nil {
		var tooLarge *http.MaxBytesError
		if errors.As(err, &tooLarge) {
			writeError(w, http.StatusRequestEntityTooLarge, codeTooLarge, "request body is too large")
		} else {
			// The decoder's message can quote the input, so it is not sent.
			writeError(w, http.StatusBadRequest, codeInvalid, "request body is not valid JSON for this endpoint")
		}
		done()
		req.wipe()
		return nil, nil, false
	}
	return &req, func() { done(); req.wipe() }, true
}

func (s *Server) vaultStatus(w http.ResponseWriter, r *http.Request) {
	if err := s.vault.Refresh(r.Context()); err != nil {
		s.writeVaultError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, s.vault.Status())
}

func (s *Server) vaultActivity(w http.ResponseWriter, r *http.Request) {
	s.vault.Touch()
	w.WriteHeader(http.StatusNoContent)
}

func (s *Server) vaultLock(w http.ResponseWriter, r *http.Request) {
	if err := s.vault.Lock(r.Context()); err != nil {
		s.writeVaultError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, s.vault.Status())
}

func (s *Server) vaultUnlock(w http.ResponseWriter, r *http.Request) {
	req, done, ok := readVaultRequest(w, r)
	if !ok {
		return
	}
	defer done()
	var c vault.Credential
	switch {
	case req.Passphrase != nil && req.RecoveryKey == nil:
		c.Passphrase = req.Passphrase
	case req.RecoveryKey != nil && req.Passphrase == nil:
		c.RecoveryKey = req.RecoveryKey
	default:
		writeError(w, http.StatusBadRequest, codeInvalid, "send either passphrase or recovery_key")
		return
	}
	if err := s.vault.Unlock(r.Context(), c); err != nil {
		s.writeVaultError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, s.vault.Status())
}

func (s *Server) vaultPassphrase(w http.ResponseWriter, r *http.Request) {
	req, done, ok := readVaultRequest(w, r)
	if !ok {
		return
	}
	defer done()
	var c vault.Credential
	switch {
	case req.CurrentPassphrase != nil && req.RecoveryKey == nil:
		c.Passphrase = req.CurrentPassphrase
	case req.RecoveryKey != nil && req.CurrentPassphrase == nil:
		c.RecoveryKey = req.RecoveryKey
	default:
		writeError(w, http.StatusBadRequest, codeInvalid, "send either current_passphrase or recovery_key")
		return
	}
	if req.NewPassphrase == nil {
		writeError(w, http.StatusBadRequest, codeInvalid, "new_passphrase is required")
		return
	}
	if err := s.vault.ChangePassphrase(r.Context(), c, req.NewPassphrase); err != nil {
		s.writeVaultError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, s.vault.Status())
}

func (s *Server) vaultSetup(w http.ResponseWriter, r *http.Request) { s.vaultTwoStep(w, r, false) }

func (s *Server) vaultEncrypt(w http.ResponseWriter, r *http.Request) { s.vaultTwoStep(w, r, true) }

// vaultTwoStep serves /setup and /encrypt. "begin" returns a recovery key and
// writes nothing; "confirm" proves it was copied and only then applies it.
// /setup also accepts "plain", for a journal without encryption.
func (s *Server) vaultTwoStep(w http.ResponseWriter, r *http.Request, encrypt bool) {
	req, done, ok := readVaultRequest(w, r)
	if !ok {
		return
	}
	defer done()
	switch {
	case req.Mode == "plain" && !encrypt:
		if err := s.vault.SetupPlain(r.Context()); err != nil {
			s.writeVaultError(w, err)
			return
		}
		writeJSON(w, http.StatusOK, s.vault.Status())

	case req.Mode == "begin":
		if req.Passphrase == nil {
			writeError(w, http.StatusBadRequest, codeInvalid, "passphrase is required")
			return
		}
		p, err := s.vault.Begin(encrypt, req.Passphrase)
		if err != nil {
			s.writeVaultError(w, err)
			return
		}
		// Built by hand, as bytes, so the key can be wiped after it is sent.
		// The response writer's own buffer is out of our reach.
		b := make([]byte, 0, 256)
		b = append(b, `{"token":"`...)
		b = append(b, p.Token...)
		b = append(b, `","recovery_key":"`...)
		b = append(b, p.RecoveryKey...)
		b = fmt.Appendf(b, `","confirm_groups":[%d,%d],"expires_in_seconds":%d}`+"\n",
			p.ConfirmGroups[0], p.ConfirmGroups[1], int(p.ExpiresIn.Seconds()))
		w.Header().Set("Content-Type", "application/json; charset=utf-8")
		w.WriteHeader(http.StatusOK)
		w.Write(b)
		for i := range b {
			b[i] = 0
		}
		for i := range p.RecoveryKey {
			p.RecoveryKey[i] = 0
		}

	case req.Mode == "confirm":
		groups := make([][]byte, len(req.Groups))
		for i, g := range req.Groups {
			groups[i] = g
		}
		// Encrypting a journal with thousands of photos takes longer than any
		// fixed write timeout. It also must not be abandoned because the browser
		// went away: it either finishes or rolls back by itself, and the UI reads
		// the result from /status.
		http.NewResponseController(w).SetWriteDeadline(time.Time{})
		res, err := s.vault.Confirm(context.WithoutCancel(r.Context()), encrypt, req.Token, groups)
		if err != nil {
			s.writeVaultError(w, err)
			return
		}
		st := s.vault.Status()
		writeJSON(w, http.StatusOK, map[string]any{
			"status":          st,
			"removed_copies":  res.Removed,
			"removed_photos":  res.Photos,
			"failed_removals": res.Failed,
		})

	default:
		writeError(w, http.StatusBadRequest, codeInvalid, "mode must be begin or confirm"+map[bool]string{false: ", or plain", true: ""}[encrypt])
	}
}

// writeVaultError maps vault errors to responses. Messages say what the owner
// can act on and no more: never the input, and nothing about which part of a
// credential was wrong.
func (s *Server) writeVaultError(w http.ResponseWriter, err error) {
	var (
		problem  *vault.ProblemError
		throttle *vault.ThrottledError
		recovery *vault.RecoveryKeyError
		wrong    *vault.WrongStateError
	)
	switch {
	case errors.Is(err, vault.ErrLocked):
		writeError(w, http.StatusLocked, codeLocked, "the journal is locked")
	case errors.Is(err, vault.ErrNeedsSetup):
		writeError(w, http.StatusLocked, codeNeedsSetup, "the journal has not been set up yet")
	case errors.As(err, &problem):
		writeError(w, http.StatusLocked, codeVaultProblem, problem.Problem.Message)
	case errors.Is(err, vault.ErrBusy):
		writeError(w, http.StatusConflict, codeBusy, "another vault operation is in progress; try again in a moment")
	case errors.Is(err, vault.ErrBadCredentials):
		writeError(w, http.StatusUnauthorized, codeBadCredentials, "That did not work. Check the passphrase or recovery key and try again.")
	case errors.Is(err, vault.ErrKeyMismatch):
		writeError(w, http.StatusConflict, codeKeyMismatch, "The passphrase is right, but it does not open this journal.db. vault.json and journal.db seem to come from different copies of the journal; put matching files back together.")
	case errors.As(err, &throttle):
		secs := int(throttle.RetryAfter.Seconds()) + 1
		w.Header().Set("Retry-After", strconv.Itoa(secs))
		writeError(w, http.StatusTooManyRequests, codeThrottled, fmt.Sprintf("Too many wrong attempts. Wait %d seconds and try again.", secs))
	case errors.Is(err, vault.ErrPassphraseTooShort):
		writeError(w, http.StatusBadRequest, codePassphraseShort, fmt.Sprintf("Use at least %d characters. A few random words works well.", vault.MinPassphraseChars))
	case errors.Is(err, vault.ErrBadPassphraseText):
		writeError(w, http.StatusBadRequest, codeInvalid, "That passphrase is not valid text, or it is too long.")
	case errors.As(err, &recovery):
		writeError(w, http.StatusBadRequest, codeBadRecoveryKey, recovery.Message)
	case errors.Is(err, vault.ErrNoPending):
		writeError(w, http.StatusGone, codeNoPending, "This setup expired or was replaced. Start again to get a new recovery key.")
	case errors.Is(err, vault.ErrConfirmMismatch):
		writeError(w, http.StatusBadRequest, codeConfirmMismatch, "Those groups do not match the recovery key. Compare them with the copy you saved.")
	case errors.Is(err, vault.ErrTooManyConfirms):
		writeError(w, http.StatusGone, codeNoPending, "Too many wrong tries. Start again to get a new recovery key.")
	case errors.Is(err, vault.ErrNotEncrypted):
		writeError(w, http.StatusConflict, codeWrongState, "the journal is not encrypted")
	case errors.Is(err, vault.ErrAlreadyEncrypted):
		writeError(w, http.StatusConflict, codeWrongState, "the journal is already encrypted")
	case errors.As(err, &wrong):
		writeError(w, http.StatusConflict, codeWrongState, "that is not possible while the journal is "+string(wrong.State))
	case errors.Is(err, store.ErrSchemaTooNew):
		writeError(w, http.StatusConflict, codeWrongState, "This journal was written by a newer version of AI Journal. Update the app to open it.")
	case errors.Is(err, vault.ErrPhotosDamaged):
		writeError(w, http.StatusConflict, codePhotosDamaged, "Some photo files are missing or do not match what was stored, so the journal was not encrypted and nothing was changed. Open the entries with missing photos, remove those photos, and try again.")
	case errors.Is(err, vault.ErrStrayPhotos):
		writeError(w, http.StatusConflict, codeStrayPhotos, "The photo folders (media and thumbs in the data folder) hold files that are not part of the journal, so the journal was not encrypted and nothing was changed. Move those files elsewhere, or delete them, and try again.")
	case errors.Is(err, vault.ErrNoSpace):
		writeError(w, http.StatusInsufficientStorage, codeNoSpace, "There is not enough free disk space to encrypt safely. Free some space, or move the data folder to a bigger disk.")
	default:
		s.writeStoreError(w, err)
	}
}
