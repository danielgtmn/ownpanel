package worker

import (
	"context"
	"errors"
	"fmt"
	"net"
	"strings"
	"testing"
	"time"

	"github.com/danielgtmn/depot/s3"
	backuprepo "github.com/danielgtmn/ownpanel/internal/backup/repo"
)

func TestCodeFor(t *testing.T) {
	// A port nobody listens on: a real refused connection.
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	addr := ln.Addr().String()
	ln.Close()
	_, dialErr := net.DialTimeout("tcp", addr, time.Second)
	if dialErr == nil {
		t.Skip("the closed port answered")
	}

	for _, tc := range []struct {
		err  error
		want string
	}{
		{fmt.Errorf("sftp: connect: %w", dialErr), CodeUnreachable},
		{fmt.Errorf("sftp: connect: %w", &net.DNSError{Err: "no such host", Name: "nowhere.invalid", IsNotFound: true}), CodeUnreachable},
		{errors.New("sftp: connect: dial tcp: lookup nowhere.invalid: no such host"), CodeUnreachable},
		{fmt.Errorf("sftp: connect: %w", context.DeadlineExceeded), CodeTimeout},
		{errors.New("sftp: ssh: handshake failed: ssh: unable to authenticate, attempted methods [none password], no supported methods remain"), CodeSignIn},
		{errors.New("sftp: ssh: handshake failed: sftp: host key ssh-ed25519 SHA256:abc is not one of the configured HostKeys"), CodeHostKey},
		{errors.New(`sftp: root "backups": sftp: no such file`), CodeFolder},
		{errors.New(`sftp: permission denied ("denied")`), CodeDenied},
		{errors.New("sftp: connection lost: EOF"), CodeConnLost},
		{fmt.Errorf("put: %w", &s3.Error{StatusCode: 404, Code: "NoSuchBucket"}), CodeBucket},
		{&s3.Error{StatusCode: 403, Code: "InvalidAccessKeyId"}, CodeSignIn},
		{&s3.Error{StatusCode: 403, Code: "SignatureDoesNotMatch"}, CodeSignIn},
		{&s3.Error{StatusCode: 403, Code: "AccessDenied"}, CodeDenied},
		{&s3.Error{StatusCode: 500}, CodeRefused},
		{fmt.Errorf("open: %w", backuprepo.ErrWrongKey), CodeWrongKey},
		{fmt.Errorf("open: %w", backuprepo.ErrFormat), CodeDamaged},
		{fmt.Errorf("restore: %w", backuprepo.ErrNothingSelected), CodeNotFound},
		{backuprepo.ErrSnapshotNotFound, CodeNotFound},
		{fmt.Errorf("wrapped: %w", &TargetError{Code: CodeTooLarge, Msg: "x"}), CodeTooLarge},
		{errors.New("something else"), ""},
		{&TargetError{Code: CodeLocked, Msg: "x"}, CodeLocked},
	} {
		if got := CodeOf(tc.err); got != tc.want {
			t.Errorf("%v: code %q, want %q", tc.err, got, tc.want)
		}
	}
	// A target error without a code is read by its text.
	if got := CodeOf(&TargetError{Msg: "sftp: connect: dial tcp 10.0.0.1:22: connect: connection refused"}); got != CodeUnreachable {
		t.Errorf("text of a target error: %q", got)
	}
}

func TestSkippedOf(t *testing.T) {
	long := make([]byte, 1000)
	for i := range long {
		long[i] = 'a'
	}
	var in []backuprepo.SkippedEntry
	for range 8 {
		in = append(in, backuprepo.SkippedEntry{Path: "caf\xe9/" + string(long), Reason: "special file"})
	}
	out := SkippedOf(in)
	if len(out) != MaxSkippedReported {
		t.Fatalf("%d entries", len(out))
	}
	if p := out[0].Path; len(p) > MaxSkippedPath+8 || !strings.HasPrefix(p, "caf\uFFFD/") {
		t.Errorf("path %q", p)
	}
}
