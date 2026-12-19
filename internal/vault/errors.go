package vault

import (
	"errors"
	"fmt"
	"time"
)

var (
	ErrLocked             = errors.New("vault: the journal is locked")
	ErrNeedsSetup         = errors.New("vault: the journal has not been set up")
	ErrBusy               = errors.New("vault: another vault operation is in progress")
	ErrBadCredentials     = errors.New("vault: wrong passphrase or recovery key")
	ErrKeyMismatch        = errors.New("vault: the key is right but does not open journal.db")
	ErrPassphraseTooShort = fmt.Errorf("vault: passphrase is shorter than %d characters", MinPassphraseChars)
	ErrBadPassphraseText  = errors.New("vault: passphrase is not valid text")
	ErrNoPending          = errors.New("vault: no setup in progress, or it expired")
	ErrConfirmMismatch    = errors.New("vault: the retyped part of the recovery key does not match")
	ErrTooManyConfirms    = errors.New("vault: too many wrong confirmations")
	ErrNotEncrypted       = errors.New("vault: the journal is not encrypted")
	ErrAlreadyEncrypted   = errors.New("vault: the journal is already encrypted")
	ErrNoSpace            = errors.New("vault: not enough free disk space")
)

// WrongStateError means the operation does not fit the vault's current state.
type WrongStateError struct{ State State }

func (e *WrongStateError) Error() string {
	return "vault: not possible while the state is " + string(e.State)
}

// ProblemError means the data folder is in a state that needs the owner's
// attention. Nothing was changed.
type ProblemError struct{ Problem Problem }

func (e *ProblemError) Error() string { return "vault: " + e.Problem.Code }

// ThrottledError means too many wrong tries; try again after RetryAfter.
type ThrottledError struct{ RetryAfter time.Duration }

func (e *ThrottledError) Error() string { return "vault: too many wrong attempts" }

// RecoveryKeyError describes why typed text is not a recovery key. The message
// is safe to show.
type RecoveryKeyError struct{ Message string }

func (e *RecoveryKeyError) Error() string { return "vault: " + e.Message }
