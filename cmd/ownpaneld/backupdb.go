package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"syscall"
	"time"

	"github.com/danielgtmn/ownpanel/internal/backup"
)

// backupDBCommand is the internal command that writes a copy of the panel's
// database to stdout (backup.WriteDB). The backup runs it as the owner of the
// data directory, so root never opens the database there and never leaves
// files of its own (-wal, -shm) behind that ownpaneld could not open.
const backupDBCommand = "backup-db"

func runBackupDB(args []string) error {
	fs := flag.NewFlagSet(backupDBCommand, flag.ExitOnError)
	dir := fs.String("data", "", "data directory of the daemon")
	fs.Parse(args)
	if *dir == "" {
		return errors.New("needs -data")
	}
	return backup.WriteDB(os.Stdout, *dir)
}

// dbSource returns how the backup copies the database in dataDir: as a child
// process running as the directory's owner when we run as root and someone
// else owns it; nil (copied here) otherwise.
func dbSource(ctx context.Context, dataDir string) (backup.DBSource, error) {
	fi, err := os.Lstat(dataDir)
	if err != nil {
		return nil, err
	}
	if !fi.IsDir() {
		return nil, fmt.Errorf("-data %s is not a directory", dataDir)
	}
	run, err := asOwner(ctx, fi, "copying the database as the owner of the data directory", backupDBCommand, "-data", dataDir)
	return backup.DBSource(run), err
}

// asOwner returns a function that runs ownpaneld with args as the owner of
// fi, its standard output going to w; nil when we are not root or root owns
// fi, so the caller does the work itself. The child runs in a session of its
// own (childAttr), its error output is cleaned of control characters, and it
// is killed when ctx ends.
func asOwner(ctx context.Context, fi fs.FileInfo, what string, args ...string) (func(w io.Writer) error, error) {
	st, ok := fi.Sys().(*syscall.Stat_t)
	if !ok || os.Geteuid() != 0 || st.Uid == 0 {
		return nil, nil
	}
	return asUser(ctx, st.Uid, st.Gid, what, args...)
}

// asUser is asOwner for a given uid and gid (neither of them 0: no root
// user and no root group), with no extra groups.
func asUser(ctx context.Context, uid, gid uint32, what string, args ...string) (func(w io.Writer) error, error) {
	if uid == 0 {
		return nil, fmt.Errorf("%s: refusing to run it as root", what)
	}
	if gid == 0 {
		return nil, fmt.Errorf("%s: refusing to run it with the root group", what)
	}
	self, err := os.Executable()
	if err != nil {
		return nil, err
	}
	return func(w io.Writer) error {
		cmd := exec.CommandContext(ctx, self, args...)
		cmd.WaitDelay = 10 * time.Second
		cmd.Dir = "/"
		cmd.Env = []string{"PATH=/usr/sbin:/usr/bin:/sbin:/bin", "TMPDIR=" + os.TempDir()}
		cmd.Stdout, cmd.Stderr = w, &cleanWriter{w: os.Stderr}
		cmd.SysProcAttr = childAttr(&syscall.Credential{Uid: uid, Gid: gid, Groups: []uint32{}})
		if err := cmd.Run(); err != nil {
			if ctx.Err() != nil {
				return fmt.Errorf("%s: %w", what, ctx.Err())
			}
			return fmt.Errorf("%s: %w", what, err)
		}
		return nil
	}, nil
}

// progressPrefix starts a progress line of a child on stderr.
const progressPrefix = "progress "
