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
	"github.com/danielgtmn/ownpanel/internal/backup/worker"
)

// backupMailCommand is the internal command that writes the mail data as a
// tar stream to stdout (backup.WriteMail). The backup runs it as the owner of
// the mail data, so root never reads a directory the Internet-facing mail
// service controls.
const backupMailCommand = "backup-mail-data"

// backupDBCommand is the internal command that writes a copy of the panel's
// database to stdout (backup.WriteDB). The backup runs it as the owner of the
// data directory, so root never opens the database there and never leaves
// files of its own (-wal, -shm) behind that ownpaneld could not open.
const backupDBCommand = "backup-db"

func runBackupMail(args []string) error {
	fs := flag.NewFlagSet(backupMailCommand, flag.ExitOnError)
	dir := fs.String("mail-data", "", "data directory of the mail service")
	except := checkedList{valid: worker.ValidStorageID, what: "a mailbox's storage id"}
	fs.Var(&except, "except-mailbox", "leave out the mail, calendars and contacts of the mailbox with this storage id (repeat it for more)")
	fs.Parse(args)
	if *dir == "" {
		return errors.New("needs -mail-data")
	}
	return backup.WriteMailExcept(os.Stdout, *dir, except.values)
}

func runBackupDB(args []string) error {
	fs := flag.NewFlagSet(backupDBCommand, flag.ExitOnError)
	dir := fs.String("data", "", "data directory of the daemon")
	fs.Parse(args)
	if *dir == "" {
		return errors.New("needs -data")
	}
	return backup.WriteDB(os.Stdout, *dir)
}

// mailSource returns how the backup gets the mail data in dir, without
// that of the mailboxes whose storage ids are in except: nil if there is
// none; as a child process running as the directory's owner when we run
// as root and someone else owns it; else directly.
func mailSource(ctx context.Context, dir string, except []string) (backup.MailSource, error) {
	if err := checkExcept(except, worker.ValidStorageID, "mailbox storage id"); err != nil {
		return nil, err
	}
	fi, err := os.Lstat(dir)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	if !fi.IsDir() {
		return nil, fmt.Errorf("-mail-data %s is not a directory", dir)
	}
	args := []string{backupMailCommand, "-mail-data", dir}
	for _, id := range except {
		args = append(args, "-except-mailbox", id)
	}
	run, err := asOwner(ctx, fi, "reading the mail data as its owner", args...)
	if err != nil || run != nil {
		return backup.MailSource(run), err
	}
	return func(w io.Writer) error { return backup.WriteMailExcept(w, dir, except) }, nil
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
