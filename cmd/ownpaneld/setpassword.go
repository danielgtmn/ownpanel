package main

import (
	"bufio"
	"context"
	"crypto/rand"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"github.com/danielgtmn/ownpanel/internal/backup"
	"github.com/danielgtmn/ownpanel/internal/caddy"
	"github.com/danielgtmn/ownpanel/internal/panel"
	"github.com/danielgtmn/ownpanel/internal/store"
)

// setPasswordUsage explains ownpaneld set-password.
const setPasswordUsage = `Usage: ownpaneld set-password -data <dir> -user <name> [-password-stdin]

Sets a new password for a person of the panel and ends all of their
sessions: the way back in when nobody who could set one can sign in (the
panel sends no e-mail, so there is no reset link). Run it on the server as
root (or as the owner of the panel database); the panel may keep running.
Without -password-stdin a new random password is printed.

`

// generatedPasswordLen is the length of a printed password: 24 characters
// of 32 kinds, 120 bits.
const generatedPasswordLen = 24

func runSetPassword(args []string) error {
	fs := flag.NewFlagSet("set-password", flag.ExitOnError)
	fs.Usage = func() {
		fmt.Fprint(fs.Output(), setPasswordUsage)
		fs.PrintDefaults()
	}
	dataDir := fs.String("data", "/var/lib/ownpanel", "data directory of the daemon")
	user := fs.String("user", "", "name of the person")
	fromStdin := fs.Bool("password-stdin", false, "read the new password from the first line of standard input instead of printing a new one")
	fs.Parse(args)
	if fs.NArg() > 0 {
		return fmt.Errorf("set-password: unexpected argument %q", fs.Arg(0))
	}
	if strings.TrimSpace(*user) == "" {
		fs.Usage()
		return errors.New("set-password needs -user <name>")
	}
	// Absolute, since the child runs in /.
	dir, err := filepath.Abs(*dataDir)
	if err != nil {
		return fmt.Errorf("set-password: %w", err)
	}
	if fi, err := os.Stat(dir); err != nil {
		return fmt.Errorf("set-password: %w", err)
	} else if !fi.IsDir() {
		return fmt.Errorf("set-password: -data %s is not a directory", dir)
	}
	db, err := os.Stat(filepath.Join(dir, backup.DBFile))
	if err != nil {
		return fmt.Errorf("set-password: no panel database in %s: %w", dir, err)
	}
	if !db.Mode().IsRegular() {
		return fmt.Errorf("set-password: %s is not a file", filepath.Join(dir, backup.DBFile))
	}

	password := ""
	if *fromStdin {
		if password, err = readPasswordLine(os.Stdin); err != nil {
			return err
		}
	} else if password, err = randomPassword(); err != nil {
		return err
	}

	// Root never opens a database it does not own: files SQLite makes next
	// to it (-wal, -shm) would belong to root, and the panel could not open
	// them. The owner of the database does the work. A database root owns
	// (a panel run as root) is opened here.
	if st, ok := db.Sys().(*syscall.Stat_t); ok && os.Geteuid() == 0 && st.Uid != 0 {
		if err := setPasswordAsOwner(dir, *user, password, st.Uid, st.Gid); err != nil {
			return err
		}
	} else if err := setPassword(dir, *user, password); err != nil {
		return err
	}
	name := strings.TrimSpace(*user)
	if !*fromStdin {
		fmt.Printf("New password for %s: %s\n", name, password)
	}
	fmt.Printf("All sessions of %s were ended. Sign in with the new password and change it under your account.\n", name)
	return nil
}

// setPasswordChildCommand is the internal command that sets the password
// as the owner of the panel database; the password comes on stdin.
const setPasswordChildCommand = "set-password-as-owner"

func setPasswordAsOwner(dataDir, user, password string, uid, gid uint32) error {
	if gid == 0 {
		return errors.New("set-password: the panel database belongs to the root group; refusing to run as it")
	}
	self, err := os.Executable()
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	cmd := exec.CommandContext(ctx, self, setPasswordChildCommand, "-data", dataDir, "-user", user)
	cmd.WaitDelay = 10 * time.Second
	cmd.Dir = "/"
	cmd.Env = []string{"PATH=/usr/sbin:/usr/bin:/sbin:/bin", "TMPDIR=" + os.TempDir()}
	cmd.Stdin = strings.NewReader(password + "\n")
	cmd.Stdout, cmd.Stderr = os.Stderr, &cleanWriter{w: os.Stderr}
	cmd.SysProcAttr = childAttr(&syscall.Credential{Uid: uid, Gid: gid, Groups: []uint32{}})
	if err := cmd.Run(); err != nil {
		return fmt.Errorf("set-password: as the owner of the database in %s: %w", dataDir, err)
	}
	return nil
}

func runSetPasswordChild(args []string) error {
	fs := flag.NewFlagSet(setPasswordChildCommand, flag.ExitOnError)
	dataDir := fs.String("data", "", "data directory of the daemon")
	user := fs.String("user", "", "name of the person")
	fs.Parse(args)
	password, err := readPasswordLine(os.Stdin)
	if err != nil {
		return err
	}
	return setPassword(*dataDir, *user, password)
}

// setPassword opens the panel on the data directory, without serving
// anything, and sets the password through it. SQLite lets this run next to
// a running panel.
func setPassword(dataDir, user, password string) error {
	st, err := store.Open(filepath.Join(dataDir, backup.DBFile))
	if err != nil {
		return err
	}
	defer st.Close()
	svc, err := panel.New(panel.Config{
		Store: st,
		Web:   noWeb{},
		// Never built or loaded: the web server is not touched here.
		Caddy: caddy.Options{AdminListen: "127.0.0.1:2019", StorageDir: filepath.Join(dataDir, "caddy"),
			TLSMode: caddy.TLSOff, HTTPPort: 80, HTTPSPort: 443},
	})
	if err != nil {
		return err
	}
	if err := svc.SetPasswordOnServer(context.Background(), panel.System, user, password); err != nil {
		return fmt.Errorf("set-password: %w", err)
	}
	return nil
}

// noWeb is the web server of a panel that only changes data.
type noWeb struct{}

func (noWeb) Load(context.Context, any) error {
	return errors.New("the web server is not changed by this command")
}

// readPasswordLine reads the first line of r, without its line end.
func readPasswordLine(r io.Reader) (string, error) {
	line, err := bufio.NewReader(io.LimitReader(r, 4096)).ReadString('\n')
	if err != nil && !errors.Is(err, io.EOF) {
		return "", err
	}
	line = strings.TrimRight(line, "\r\n")
	if line == "" {
		return "", errors.New("set-password: no password on standard input")
	}
	return line, nil
}

// randomPassword returns generatedPasswordLen characters without ones that
// are easy to mix up.
func randomPassword() (string, error) {
	const alphabet = "abcdefghjkmnpqrstuvwxyz23456789A" // 32: every byte maps evenly
	b := make([]byte, generatedPasswordLen)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	for i := range b {
		b[i] = alphabet[int(b[i])%32]
	}
	return string(b), nil
}
