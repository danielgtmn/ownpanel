package main

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"time"

	"github.com/danielgtmn/ownpanel/internal/backup"
	backuprepo "github.com/danielgtmn/ownpanel/internal/backup/repo"
	"github.com/danielgtmn/ownpanel/internal/backup/target"
)

// services are the units that must not run while a restore writes their data.
var services = []string{"ownpaneld", "ownpanel-caddy"}

const restoreUsage = `usage: ownpaneld restore -list [flags]
       ownpaneld restore -snapshot <id|latest> [flags]

Restores a whole server from a backup target, described as for
"ownpaneld backup-target" (-target). Asks for the recovery key (or reads it
from -recovery-key-file, from ` + recoveryKeyEnv + `, or from standard input
when that is not a terminal). The services must be stopped:
  systemctl stop ownpaneld ownpanel-caddy

Backups from versions with e-mail also hold the stored mail. E-mail moved
to OwnMail (https://github.com/danielgtmn/ownmail): a restore leaves it
out, and the backup keeps it.

As root, downloading and decrypting happen in a process running as the
user ` + backupUser + `; root only writes what it passes on, below the
data directories, and never talks to the network.

`

func runRestore(args []string) error {
	fs := flag.NewFlagSet("restore", flag.ExitOnError)
	fs.Usage = func() { fmt.Fprint(fs.Output(), restoreUsage); fs.PrintDefaults() }
	targetFile := fs.String("target", target.DefaultFile, "settings of the target (mode 0600); "+target.EnvPrefix+"* variables override them")
	list := fs.Bool("list", false, "list the backups on the target and stop")
	snapshot := fs.String("snapshot", "", "the backup to restore: its id (see -list) or latest")
	keyFile := fs.String("recovery-key-file", "", "read the recovery key from this file instead of asking for it")
	dataDir := fs.String("data", "/var/lib/ownpanel", "data directory of the daemon")
	caddyStorage := fs.String("caddy-storage", defaultCaddyStorage, "Caddy's certificate storage; if its parent does not exist, caddy in the data directory")
	moveAside := fs.Bool("move-aside", false, "rename data that is in the way to <name>.before-restore-<UTC time> instead of stopping")
	retiredMailFlags(fs, []string{"mail-data"}, []string{"no-mail"})
	fs.Parse(args)
	warnRetiredFlags(fs)
	if fs.NArg() > 0 {
		return fmt.Errorf("restore: unexpected argument %q", fs.Arg(0))
	}
	if *list == (*snapshot != "") {
		fs.Usage()
		return errors.New("restore needs either -list or -snapshot")
	}

	if !*list {
		if running := runningServices(context.Background()); len(running) > 0 {
			return fmt.Errorf("restore: stop the services first: systemctl stop %s", strings.Join(running, " "))
		}
	}
	cfg, err := loadTarget(*targetFile)
	if err != nil {
		return err
	}
	// Before Ctrl-C is caught below, so it still ends the program at the
	// prompt.
	key, err := readRecoveryKey(*keyFile)
	if err != nil {
		return err
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	go func() {
		// After the first Ctrl-C, a second one ends the program.
		<-ctx.Done()
		stop()
	}()
	req := targetRequest{Op: "list", Target: cfg, Key: key.Reveal()}
	fmt.Fprintf(os.Stderr, "Target: %s\n", cfg)
	if *list {
		resp, err := runTargetChild(ctx, req, nil)
		if err != nil {
			return err
		}
		return printResponse(os.Stdout, "list", resp)
	}

	layout := backup.Layout{
		Data: *dataDir, CaddyStorage: *caddyStorage,
		DataUser: "ownpanel", CaddyUser: "caddy",
	}
	if _, err := os.Stat(filepath.Dir(*caddyStorage)); err != nil {
		// As in the backup: without Caddy's directory, its storage is in the
		// data directory (a server from before it moved, or a development setup).
		layout.CaddyStorage = filepath.Join(*dataDir, backup.CaddyDir)
		layout.CaddyUser = layout.DataUser
	}
	req.Op, req.Snapshot = "restore", *snapshot
	// The apps' data goes back app by app once the apps run again (from
	// the panel, or ownpaneld restore-app-data). The mail of backups from
	// versions with e-mail is not even read.
	req.Exclude = []string{backup.AppDataDir, backup.DatabasesDir, backup.MailDir, backup.MailTLSDir}
	start := time.Now()
	last := start
	opts := backup.TargetRestoreOptions{
		MoveAside: *moveAside,
		Chown:     os.Geteuid() == 0,
		Progress: func(p backuprepo.RestoreProgress) {
			if now := time.Now(); now.Sub(last) >= 2*time.Second {
				last = now
				fmt.Fprintf(os.Stderr, "  %d files, %s\n", p.Files, size(p.Bytes))
			}
		},
	}
	var rep backup.TargetRestoreReport
	var parts []string
	_, err = runTargetChildStream(ctx, req, nil, func(r io.Reader) error {
		var head restoreHead
		hr := &frameReader{r: r}
		dec := json.NewDecoder(io.LimitReader(hr, maxRestoreHead))
		if err := dec.Decode(&head); err != nil {
			if errors.Is(err, errFromChild) {
				return err
			}
			return fmt.Errorf("restore: the backup process sent no valid start: %w", err)
		}
		if _, err := io.Copy(io.Discard, hr); err != nil {
			return err
		}
		fmt.Fprintf(os.Stderr, "Restoring backup %s\n", clean(head.ID))
		parts = head.Parts
		content := &frameReader{r: r}
		var err error
		rep, err = backup.RestoreTarget(ctx, backup.RestoreSource{
			Parts: head.Parts, Listing: &frameReader{r: r}, Content: content,
		}, layout, opts)
		if err != nil {
			return err
		}
		// The end of the section, after the tar stream's own end.
		_, err = io.Copy(io.Discard, content)
		return err
	})
	printChanged(os.Stderr, rep)
	if err != nil {
		if rep.Files+rep.Dirs+rep.Links > 0 {
			fmt.Fprintf(os.Stderr, "The restore stopped after %d files; what it wrote is still there.\n", rep.Files)
		}
		return err
	}
	// The mail parts are excluded above, so they are not in rep.Skipped;
	// the snapshot's own list tells whether it had them.
	skipped := rep.Skipped
	for _, p := range []string{backup.MailDir, backup.MailTLSDir} {
		if slices.Contains(parts, p) && !slices.Contains(skipped, p) {
			skipped = append(skipped, p)
		}
	}
	printSkippedParts(os.Stderr, skipped)
	if slices.Contains(parts, backup.AppDataDir) {
		fmt.Fprintln(os.Stderr, "The data of the apps is restored app by app once the apps run again: on each app's page (Stored data → Restore from a backup).")
	}
	if slices.Contains(parts, backup.DatabasesDir) {
		fmt.Fprintln(os.Stderr, "Databases are restored one by one once they run again: on each database's page (Restore from a backup).")
	}
	fmt.Fprintf(os.Stderr, "Restored %s: %d files, %d folders, %d links, %s in %s.\n",
		strings.Join(rep.Parts, ", "), rep.Files, rep.Dirs, rep.Links, size(rep.Bytes), time.Since(start).Round(time.Second))
	fmt.Fprintf(os.Stderr, "Start the services: systemctl start %s\n", strings.Join(reversed(services), " "))
	return nil
}

// mailLeftOut says why the mail parts of a backup from a version with
// e-mail are not restored.
const mailLeftOut = "E-mail moved to OwnMail; the stored mail in this backup is left out (the backup keeps it)."

// printSkippedParts prints the parts of the backup that were not restored. The
// names come from the backup.
func printSkippedParts(w io.Writer, skipped []string) {
	var other []string
	mail := false
	for _, p := range skipped {
		if p == backup.MailDir || p == backup.MailTLSDir {
			mail = true
			continue
		}
		other = append(other, p)
	}
	if len(other) > 0 {
		fmt.Fprintf(w, "Not restored: %s\n", clean(strings.Join(other, ", ")))
	}
	if mail {
		fmt.Fprintln(w, mailLeftOut)
	}
}

// printChanged prints what the restore moved aside or removed. The names
// come from the backup.
func printChanged(w io.Writer, rep backup.TargetRestoreReport) {
	for _, p := range rep.Moved {
		fmt.Fprintf(w, "Moved aside: %s\n", clean(p))
	}
	for _, p := range rep.Removed {
		fmt.Fprintf(w, "Removed stale %s\n", clean(p))
	}
}

// runningServices returns the services systemd runs; none without systemd.
func runningServices(ctx context.Context) []string {
	systemctl, err := exec.LookPath("systemctl")
	if err != nil {
		return nil
	}
	var running []string
	for _, s := range services {
		out, _ := exec.CommandContext(ctx, systemctl, "is-active", s+".service").Output()
		switch strings.TrimSpace(string(out)) {
		case "active", "activating", "deactivating", "reloading", "refreshing":
			running = append(running, s)
		}
	}
	return running
}

// readRecoveryKey reads the key from file, else from recoveryKeyEnv, else
// from the terminal without echo, else the first line of standard input. Never from a flag: flags end
// up in the shell history and the process list.
func readRecoveryKey(file string) (backuprepo.RecoveryKey, error) {
	var text string
	switch {
	case file == "" && os.Getenv(recoveryKeyEnv) != "":
		text = os.Getenv(recoveryKeyEnv)
	case file != "":
		f, err := os.Open(file)
		if err != nil {
			return backuprepo.RecoveryKey{}, err
		}
		defer f.Close()
		fi, err := f.Stat()
		if err != nil {
			return backuprepo.RecoveryKey{}, err
		}
		if !fi.Mode().IsRegular() {
			return backuprepo.RecoveryKey{}, fmt.Errorf("restore: %s is not a file", file)
		}
		b, err := io.ReadAll(io.LimitReader(f, 4<<10))
		if err != nil {
			return backuprepo.RecoveryKey{}, err
		}
		text = string(b)
	case isTerminal(os.Stdin):
		fmt.Fprint(os.Stderr, "Recovery key: ")
		echo := exec.Command("stty", "-echo")
		echo.Stdin = os.Stdin
		hidden := echo.Run() == nil
		echoOn := func() {
			if hidden {
				on := exec.Command("stty", "echo")
				on.Stdin = os.Stdin
				on.Run()
			}
		}
		// Ctrl-C at the prompt ends the program, with the echo back on.
		sig := make(chan os.Signal, 1)
		signal.Notify(sig, os.Interrupt, syscall.SIGTERM)
		done := make(chan struct{})
		go func() {
			select {
			case <-sig:
				echoOn()
				fmt.Fprintln(os.Stderr)
				os.Exit(130)
			case <-done:
			}
		}()
		line, err := bufio.NewReader(io.LimitReader(os.Stdin, 4<<10)).ReadString('\n')
		signal.Stop(sig)
		close(done)
		echoOn()
		fmt.Fprintln(os.Stderr)
		if err != nil && !errors.Is(err, io.EOF) {
			return backuprepo.RecoveryKey{}, err
		}
		text = line
	default:
		line, err := bufio.NewReader(io.LimitReader(os.Stdin, 4<<10)).ReadString('\n')
		if err != nil && !errors.Is(err, io.EOF) {
			return backuprepo.RecoveryKey{}, err
		}
		text = line
	}
	if strings.TrimSpace(text) == "" {
		return backuprepo.RecoveryKey{}, errors.New("restore: no recovery key given")
	}
	return backuprepo.ParseRecoveryKey(text)
}

func isTerminal(f *os.File) bool {
	fi, err := f.Stat()
	return err == nil && fi.Mode()&fs.ModeCharDevice != 0
}

func reversed(s []string) []string {
	out := make([]string, len(s))
	for i, v := range s {
		out[len(s)-1-i] = v
	}
	return out
}
