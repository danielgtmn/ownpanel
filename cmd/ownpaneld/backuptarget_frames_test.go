package main

import (
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/danielgtmn/depot/local"
	backuprepo "github.com/danielgtmn/ownpanel/internal/backup/repo"
	"github.com/danielgtmn/ownpanel/internal/backup/target"
	"github.com/danielgtmn/panzerschrank"
)

func frame(typ byte, n uint32, body string) []byte {
	var hdr [5]byte
	hdr[0] = typ
	binary.BigEndian.PutUint32(hdr[1:], n)
	return append(hdr[:], body...)
}

func cat(parts ...[]byte) []byte { return bytes.Join(parts, nil) }

// Malformed streams from the parent end the part with an error, never with
// a short part that looks complete.
func TestFrameReaderMalformed(t *testing.T) {
	for _, tc := range []struct {
		name, want string
		in         []byte
	}{
		{"unknown type", "bad frame", frame('z', 0, "")},
		{"oversize", "too large", frame(frameData, maxFrame+1, "")},
		{"end with data", "bad frame", frame(frameEnd, 1, "x")},
		{"error frame", "disk on fire?", frame(frameError, 13, "disk on fire\x1b")},
		{"error frame cut", "EOF", frame(frameError, 20, "short")},
		{"no frames", "ended early", nil},
		{"header cut", "ended early", frame(frameData, 3, "")[:3]},
		{"data cut", "unexpected EOF", frame(frameData, 10, "abc")},
		{"no end frame", "ended early", frame(frameData, 3, "abc")},
	} {
		_, err := io.ReadAll(&frameReader{r: bytes.NewReader(tc.in)})
		if err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%s: got %v, want %q", tc.name, err, tc.want)
		}
	}

	// A good stream: two data frames, an empty one, the end; the next part
	// starts right after it.
	in := cat(frame(frameData, 3, "abc"), frame(frameData, 0, ""), frame(frameData, 2, "de"), frame(frameEnd, 0, ""), frame(frameEnd, 0, ""))
	r := bytes.NewReader(in)
	got, err := io.ReadAll(&frameReader{r: r})
	if err != nil || string(got) != "abcde" {
		t.Fatalf("got %q, %v", got, err)
	}
	if got, err := io.ReadAll(&frameReader{r: r}); err != nil || len(got) != 0 {
		t.Fatalf("second part: %q, %v", got, err)
	}
}

// A child that fails before it reads the parts (here: the target is not
// set up) answers with its error; the parent stops sending instead of
// hanging on the pipe.
func TestBackupTargetChildFailsBeforeParts(t *testing.T) {
	cfg := target.Config{Kind: target.Local, Dir: t.TempDir()}
	req := targetRequest{Op: "run", Target: cfg, Key: backuprepo.NewRecoveryKey().Reveal(), Parts: []partSpec{{Name: "ownpanel.db", File: true}}}
	big := bytes.Repeat([]byte("x"), 8<<20) // more than any pipe buffer
	parts := []sourcePart{{name: "ownpanel.db", file: true, write: func(w io.Writer) error { _, err := w.Write(big); return err }}}
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	resp, err := runTargetChild(ctx, req, parts)
	if err == nil || resp.Error == "" || resp.Backup != nil {
		t.Fatalf("got %+v, %v", resp, err)
	}
	if ctx.Err() != nil {
		t.Fatal("the parent hung")
	}
}

func testBox(t *testing.T) *panzerschrank.Box {
	t.Helper()
	box, err := panzerschrank.New(bytes.Repeat([]byte{7}, panzerschrank.KeySize))
	if err != nil {
		t.Fatal(err)
	}
	return box
}

// init stores the sealed key before the target is set up and removes it
// only when the child says nothing was written, or never ran.
func TestRunInitKeepsKeyUnlessSetupFailed(t *testing.T) {
	ctx := context.Background()
	box := testBox(t)
	for _, tc := range []struct {
		name     string
		resp     targetResponse
		err      error
		wantErr  bool
		wantFile bool
	}{
		{"set up", targetResponse{TargetID: "abc"}, nil, false, true},
		{"set up, child ended badly", targetResponse{TargetID: "abc"}, errors.New("exit status 1"), false, true},
		{"set up already", targetResponse{Error: "the target is already set up", NothingWritten: true}, errors.New("the target is already set up"), true, false},
		{"cannot connect", targetResponse{Error: "connection refused", NothingWritten: true}, errors.New("connection refused"), true, false},
		{"writing failed", targetResponse{Error: "write config: connection reset"}, errors.New("write config: connection reset"), true, true},
		{"answer lost", targetResponse{}, errors.New("the backup process gave no valid result"), true, true},
		{"not started", targetResponse{}, notStartedError{errors.New("the user ownpanel-backup is missing")}, true, false},
	} {
		keyFile := filepath.Join(t.TempDir(), "backup-target.key")
		key := backuprepo.NewRecoveryKey()
		sawFile := false
		child := func(context.Context, targetRequest, []sourcePart) (targetResponse, error) {
			_, err := os.Stat(keyFile)
			sawFile = err == nil
			return tc.resp, tc.err
		}
		err := runInit(ctx, targetRequest{Op: "init"}, key, keyFile, box, child)
		if (err != nil) != tc.wantErr {
			t.Errorf("%s: error %v", tc.name, err)
		}
		if !sawFile {
			t.Errorf("%s: the key file was not written before the child ran", tc.name)
		}
		_, statErr := os.Stat(keyFile)
		if (statErr == nil) != tc.wantFile {
			t.Errorf("%s: key file there: %v, want %v", tc.name, statErr == nil, tc.wantFile)
		}
		if tc.wantFile {
			data, _ := os.ReadFile(keyFile)
			if strings.Contains(string(data), key.Reveal()) {
				t.Errorf("%s: key stored readable", tc.name)
			}
		}
	}

	// An existing key file is never replaced, and the child is not started.
	keyFile := filepath.Join(t.TempDir(), "backup-target.key")
	os.WriteFile(keyFile, []byte("old\n"), 0o600)
	started := false
	err := runInit(ctx, targetRequest{Op: "init"}, backuprepo.NewRecoveryKey(), keyFile, box,
		func(context.Context, targetRequest, []sourcePart) (targetResponse, error) {
			started = true
			return targetResponse{TargetID: "x"}, nil
		})
	if data, _ := os.ReadFile(keyFile); err == nil || started || string(data) != "old\n" {
		t.Fatalf("existing key file: %v, started %v, content %q", err, started, data)
	}
}

// Through the command line: an init that fails at the target leaves no key
// file behind, so it can simply be run again.
func TestBackupTargetInitFailureRemovesKey(t *testing.T) {
	data, etc, targetDir := t.TempDir(), t.TempDir(), t.TempDir()
	if _, err := panzerschrank.LoadOrCreateKey(filepath.Join(data, panzerschrank.KeyFile)); err != nil {
		t.Fatal(err)
	}
	s, _ := local.New(targetDir)
	if _, err := backuprepo.Init(context.Background(), s, backuprepo.NewRecoveryKey(), backuprepo.Options{}); err != nil {
		t.Fatal(err)
	}
	conf := filepath.Join(etc, "backup-target.json")
	if err := os.WriteFile(conf, []byte(`{"type": "local", "dir": "`+targetDir+`"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	keyFile := filepath.Join(etc, "backup-target.key")
	c := cli{t: t}
	out, errOut, err := c.run("backup-target", "init", "-target", conf, "-key-file", keyFile, "-data", data)
	if err == nil {
		t.Fatalf("init on a used target succeeded:\n%s", out)
	}
	if recoveryKeyPattern.MatchString(out + errOut) {
		t.Errorf("a failed init printed a recovery key:\n%s%s", out, errOut)
	}
	if _, err := os.Stat(keyFile); err == nil {
		t.Fatal("a failed init left the key file")
	}
}
