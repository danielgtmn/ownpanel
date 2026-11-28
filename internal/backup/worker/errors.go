package worker

import (
	"context"
	"crypto/x509"
	"errors"
	"net"
	"strings"
	"syscall"
	"unicode"

	"github.com/danielgtmn/depot/s3"
	backuprepo "github.com/danielgtmn/ownpanel/internal/backup/repo"
	"github.com/danielgtmn/ownpanel/internal/backup/target"
)

// Codes of errors from the process that talks to a target and of failed
// runs. The panel turns them into words for people; the error text itself
// only goes to the server log.
const (
	CodeExists       = "exists"        // set up already
	CodeNoRepository = "no_repository" // not set up
	CodeWrongKey     = "wrong_key"     // the recovery key does not fit
	CodeLocked       = "locked"        // another backup or clean-up runs
	CodeDamaged      = "damaged"       // data on the target is damaged or unknown
	CodeRemoved      = "objects_removed"
	CodeNotFound     = "not_found" // no such backup, or not what was asked for in it

	// Codes of a restore on this server.
	CodeNoMail     = "no_mail"     // the backup holds no mail of the mailbox
	CodeServerFull = "server_full" // not enough space on this server for the restore
	CodeTooLarge   = "too_large"   // more than a restore can take

	CodeUnreachable = "unreachable"     // address not found or not reachable
	CodeTimeout     = "timeout"         // no answer in time
	CodeConnLost    = "connection_lost" // the connection broke off
	CodeSignIn      = "sign_in"         // user, password or key refused
	CodeHostKey     = "host_key"        // the SFTP server's host key does not match
	CodeTLS         = "tls"             // the certificate of the server is not valid
	CodeBucket      = "bucket"          // the bucket does not exist
	CodeFolder      = "folder"          // the folder on the server does not exist
	CodeDenied      = "denied"          // the target refuses the operation
	CodeFull        = "full"            // no space left on the target
	CodeRefused     = "refused"         // the target answered with another error

	// Codes the worker sets itself.
	CodeStopped       = "stopped"        // the service stopped or ran out of time
	CodeTargetRemoved = "target_removed" // the target went before the run started
	CodeJobUnreadable = "job_unreadable" // the settings could not be read
	CodeOtherBackups  = "other_backups"  // the target holds other backups than when set up
	CodeReadData      = "read_data"      // reading the server's data failed
	CodePruneFailed   = "prune_failed"   // the backup worked, removing old ones failed
)

// TargetError is an error of the process that talks to a target, with a
// Code when it is one of the known cases.
type TargetError struct {
	Code string
	Msg  string
}

func (e *TargetError) Error() string { return e.Msg }

// CodeOf returns the code of a target error, or CodeFor of any other one
// (and of a target error without a code: CodeFor also reads the text).
func CodeOf(err error) string {
	var te *TargetError
	if errors.As(err, &te) && te.Code != "" {
		return te.Code
	}
	return CodeFor(err)
}

// CodeFor sorts an error of the repository or of a connection to a target
// into one of the codes above ("" when it fits none). It looks at the
// error values where the libraries give them and at the text where they do
// not (an SFTP status or an SSH handshake comes only as text).
func CodeFor(err error) string {
	if err == nil {
		return ""
	}
	if te := (*TargetError)(nil); errors.As(err, &te) && te.Code != "" {
		return te.Code
	}
	switch {
	case errors.Is(err, backuprepo.ErrSnapshotNotFound), errors.Is(err, backuprepo.ErrNothingSelected):
		return CodeNotFound
	case errors.Is(err, backuprepo.ErrExists):
		return CodeExists
	case errors.Is(err, backuprepo.ErrNoRepository):
		return CodeNoRepository
	case errors.Is(err, backuprepo.ErrWrongKey):
		return CodeWrongKey
	case errors.Is(err, backuprepo.ErrLocked):
		return CodeLocked
	case errors.Is(err, backuprepo.ErrObjectsRemoved):
		return CodeRemoved
	case errors.Is(err, backuprepo.ErrFormat):
		return CodeDamaged
	case errors.Is(err, context.DeadlineExceeded):
		return CodeTimeout
	case errors.Is(err, syscall.ENOSPC), errors.Is(err, syscall.EDQUOT):
		return CodeFull
	case errors.Is(err, syscall.EACCES), errors.Is(err, syscall.EPERM):
		return CodeDenied
	}
	var s3err *s3.Error
	if errors.As(err, &s3err) {
		switch s3err.Code {
		case "NoSuchBucket":
			return CodeBucket
		case "InvalidAccessKeyId", "SignatureDoesNotMatch", "InvalidToken", "ExpiredToken", "AuthorizationHeaderMalformed":
			return CodeSignIn
		case "AccessDenied", "AllAccessDisabled", "AccountProblem":
			return CodeDenied
		case "QuotaExceeded", "EntityTooLarge", "InsufficientStorage":
			return CodeFull
		}
		switch {
		case s3err.StatusCode == 401:
			return CodeSignIn
		case s3err.StatusCode == 403:
			return CodeDenied
		case s3err.StatusCode == 507:
			return CodeFull
		}
		return CodeRefused
	}
	var certErr *x509.UnknownAuthorityError
	var hostErr x509.HostnameError
	var invalidCert x509.CertificateInvalidError
	if errors.As(err, &certErr) || errors.As(err, &hostErr) || errors.As(err, &invalidCert) {
		return CodeTLS
	}

	msg := strings.ToLower(err.Error())
	has := func(subs ...string) bool {
		for _, s := range subs {
			if strings.Contains(msg, s) {
				return true
			}
		}
		return false
	}
	switch {
	case has("is not one of the configured hostkeys", "host key mismatch", "knownhosts: key mismatch"):
		return CodeHostKey
	case has("unable to authenticate", "no supported methods remain", "permission denied (publickey", "authentication failed"):
		return CodeSignIn
	case has("sftp: root ") && has("no such file", "not a directory"):
		return CodeFolder
	}

	var dnsErr *net.DNSError
	if errors.As(err, &dnsErr) {
		if dnsErr.IsTimeout {
			return CodeTimeout
		}
		return CodeUnreachable
	}
	var netErr net.Error
	if errors.As(err, &netErr) && netErr.Timeout() {
		return CodeTimeout
	}
	var opErr *net.OpError
	if errors.As(err, &opErr) && opErr.Op == "dial" {
		return CodeUnreachable
	}
	switch {
	case errors.Is(err, syscall.ECONNREFUSED), errors.Is(err, syscall.EHOSTUNREACH), errors.Is(err, syscall.ENETUNREACH):
		return CodeUnreachable
	case errors.Is(err, syscall.ECONNRESET), errors.Is(err, syscall.EPIPE), errors.Is(err, net.ErrClosed):
		return CodeConnLost
	case has("connection refused", "no such host", "no route to host", "network is unreachable", "sftp: connect:"):
		return CodeUnreachable
	case has("i/o timeout", "no answer within", "deadline exceeded"):
		return CodeTimeout
	case has("connection lost", "connection reset", "broken pipe", "unexpected eof"):
		return CodeConnLost
	case has("certificate"):
		return CodeTLS
	case has("no space left", "quota exceeded", "disk quota"):
		return CodeFull
	case has("permission denied", "access denied"):
		return CodeDenied
	}
	return ""
}

// Scrub makes error text safe to log and keep: the secrets of c and the
// recovery key are replaced, control characters become spaces, and it is
// cut to MaxErrorLen.
func Scrub(text string, c target.Config, key string) string {
	for _, secret := range []string{c.SecretAccessKey, c.Password, c.PrivateKey, c.PrivateKeyPassphrase, key} {
		if len(secret) >= 4 {
			text = strings.ReplaceAll(text, secret, "[hidden]")
		}
	}
	text = strings.Map(func(r rune) rune {
		if unicode.IsControl(r) {
			return ' '
		}
		return r
	}, text)
	if len(text) > MaxErrorLen {
		text = strings.ToValidUTF8(text[:MaxErrorLen], "") + "…"
	}
	return strings.TrimSpace(text)
}
