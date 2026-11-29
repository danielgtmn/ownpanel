package panel

import (
	"errors"
	"fmt"

	"github.com/danielgtmn/ownpanel/internal/store"
)

// Kind tells callers what went wrong without string matching.
type Kind int

const (
	// Internal is everything that is not the caller's fault (the zero value,
	// so unclassified errors land here).
	Internal Kind = iota
	// NotFound: the thing does not exist, or the actor may not see it.
	NotFound
	// Invalid: bad input (name, domain, archive, password, setup code).
	Invalid
	// Conflict: the request is fine but cannot be done in the current state
	// (nothing to go back to, name taken, last admin).
	Conflict
	// NotSynced: the change is saved, but the web server could not be updated
	// yet. The background loop keeps retrying.
	NotSynced
	// Forbidden: the actor is known but may not do this.
	Forbidden
	// Unauthenticated: nobody is signed in, or the credentials are wrong.
	Unauthenticated
	// Throttled: too many failed attempts, or an outside service's rate
	// limit was hit; try again later.
	Throttled
	// Unavailable: an outside service (e.g. the DNS provider) could not be
	// reached or failed on its side.
	Unavailable
	// TooLarge: a file or part of one is over the limit.
	TooLarge
	// NoSpace: the server has not enough free disk space for it.
	NoSpace
)

func (k Kind) String() string {
	switch k {
	case NotFound:
		return "not found"
	case Invalid:
		return "invalid"
	case Conflict:
		return "conflict"
	case NotSynced:
		return "not synced"
	case Forbidden:
		return "forbidden"
	case Unauthenticated:
		return "unauthenticated"
	case Throttled:
		return "throttled"
	case Unavailable:
		return "unavailable"
	case TooLarge:
		return "too large"
	case NoSpace:
		return "no space"
	}
	return "internal"
}

// Error is the error type of every Service method.
type Error struct {
	Kind Kind
	// Msg is meant to be shown to people as it is; for Internal errors it may
	// contain details, so front doors should not forward it.
	Msg string
	Err error // underlying cause, if any
	// Code, when set, tells programs what happened independent of Msg
	// (the API answers it as "code").
	Code string
	// Uses lists what still uses a domain, with CodeInUse (the API answers
	// it as "uses").
	Uses []DomainUse
}

// Error codes (Error.Code).
const (
	// CodeHandWrittenFilters: the mailbox's filters were written in a mail
	// program; the change replaces them only with "replace".
	CodeHandWrittenFilters = "hand_written_filters"
	// CodeNotApplied: answered with every NotSynced error, so programs can
	// tell "saved, the web or mail server catches up" from an outside service
	// that failed (Unavailable), which shares the HTTP status 502.
	CodeNotApplied = "not_applied"
	// CodeInUse: a domain can't be deleted or taken out of the panel while
	// something uses it; Error.Uses says what.
	CodeInUse = "in_use"
)

// UsesOf returns what still uses a domain when err is a CodeInUse error.
func UsesOf(err error) []DomainUse {
	var e *Error
	if errors.As(err, &e) {
		return e.Uses
	}
	return nil
}

// CodeOf returns the code of err, or "".
func CodeOf(err error) string {
	var e *Error
	if errors.As(err, &e) {
		return e.Code
	}
	return ""
}

func (e *Error) Error() string { return e.Msg }
func (e *Error) Unwrap() error { return e.Err }

// KindOf returns the kind of err, or Internal if it is not an *Error.
func KindOf(err error) Kind {
	var e *Error
	if errors.As(err, &e) {
		return e.Kind
	}
	return Internal
}

func newError(kind Kind, err error) *Error {
	return &Error{Kind: kind, Msg: err.Error(), Err: err}
}

func errorf(kind Kind, format string, args ...any) *Error {
	return &Error{Kind: kind, Msg: fmt.Sprintf(format, args...)}
}

// storeError classifies errors of the store.
func storeError(err error) error {
	switch {
	case errors.Is(err, store.ErrNotFound):
		return newError(NotFound, err)
	case errors.Is(err, store.ErrInvalid):
		return newError(Invalid, err)
	case errors.Is(err, store.ErrConflict):
		return newError(Conflict, err)
	}
	return newError(Internal, err)
}

// Problems with a backup target, in words for people. The codes come from
// internal/backup/worker (worker.Code*), which sorts the errors of the
// connection where they happen; the error text itself is technical and
// goes only to the server log (see logTargetError).
var targetProblems = map[string]struct {
	kind Kind
	msg  string
}{
	"exists":          {Conflict, "the place already holds backups"},
	"no_repository":   {Conflict, "there are no backups there: the target is not set up (or the settings point at another place)"},
	"wrong_key":       {Conflict, "the backups there were made with another recovery key"},
	"locked":          {Conflict, "a backup or clean-up is using the target right now; try again later"},
	"damaged":         {Unavailable, "data on the target is damaged or was not written by ownpanel"},
	"not_found":       {NotFound, "that backup or version is no longer on the target"},
	"no_mail":         {NotFound, "this backup holds no mail of this mailbox"},
	"server_full":     {NoSpace, "there is not enough free space on this server's disk for the restore"},
	"too_large":       {TooLarge, "the mail of this mailbox is larger than one restore can take"},
	"objects_removed": {Conflict, "a clean-up removed data while the backup ran; nothing was saved, the next backup tries again"},
	"unreachable":     {Unavailable, "the address of the target cannot be reached; check the host name or address and the port"},
	"timeout":         {Unavailable, "the target did not answer in time"},
	"connection_lost": {Unavailable, "the connection to the target broke off; try again later"},
	"sign_in":         {Unavailable, "the target refused the sign-in; check the user name, password or key"},
	"host_key":        {Unavailable, "the server's host key does not match the one given; check the host key"},
	"tls":             {Unavailable, "the target's certificate is not valid for its address"},
	"bucket":          {Unavailable, "the bucket does not exist; check its name and the region"},
	"folder":          {Unavailable, "the folder on the server does not exist; create it first or check the path"},
	"denied":          {Unavailable, "the target does not allow this; check the permissions of the account or key"},
	"full":            {Unavailable, "there is no space left on the target"},
	"refused":         {Unavailable, "the target refused the request; check its settings"},
	"stopped":         {Unavailable, "the backup was stopped before it was done (the service stopped or it ran out of time)"},
	"target_removed":  {NotFound, "the target was removed before the backup started"},
	"job_unreadable":  {Internal, "the backup settings could not be read on the server"},
	"other_backups":   {Conflict, "the target holds other backups than when it was set up; were its settings changed?"},
	"read_data":       {Internal, "the server's data could not be read for the backup"},
}

// targetProblem returns what to tell people about a problem with code (a
// worker.Code*). An unknown code gets a general message.
func targetProblem(code string) (Kind, string) {
	if p, ok := targetProblems[code]; ok {
		return p.kind, p.msg
	}
	return Unavailable, "the backup target could not be used; the server log has the details"
}
