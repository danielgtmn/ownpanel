package main

import (
	"bufio"
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"
	"text/tabwriter"
	"time"

	"github.com/danielgtmn/ownpanel/internal/backup"
	backuprepo "github.com/danielgtmn/ownpanel/internal/backup/repo"
)

// services are the units that must not run while a restore writes their data.
var services = []string{"ownpaneld", "ownpanel-mail", "ownpanel-caddy"}

const restoreUsage = `usage: ownpaneld restore -target <folder|settings file> -list
       ownpaneld restore -target <folder|settings file> -snapshot <id|latest> [flags]

Restores a whole server from a backup target. Asks for the recovery key
(or reads it from -recovery-key-file, or from standard input when that is
not a terminal). The services must be stopped:
  systemctl stop ownpaneld ownpanel-mail ownpanel-caddy

`

func runRestore(args []string) error {
	fs := flag.NewFlagSet("restore", flag.ExitOnError)
	fs.Usage = func() { fmt.Fprint(fs.Output(), restoreUsage); fs.PrintDefaults() }
	target := fs.String("target", "", "the backup target: a local folder, or a file with the target settings")
	list := fs.Bool("list", false, "list the snapshots on the target and stop")
	snapshot := fs.String("snapshot", "", "the snapshot to restore: its id (see -list) or latest")
	keyFile := fs.String("recovery-key-file", "", "read the recovery key from this file instead of asking for it")
	dataDir := fs.String("data", "/var/lib/ownpanel", "data directory of the daemon")
	mailData := fs.String("mail-data", "/var/lib/ownpanel-mail", "data directory of the mail service")
	caddyStorage := fs.String("caddy-storage", defaultCaddyStorage, "Caddy's certificate storage; if its parent does not exist, caddy in the data directory")
	noMail := fs.Bool("no-mail", false, "leave the mail data out")
	moveAside := fs.Bool("move-aside", false, "rename data that is in the way to <name>.before-restore-<UTC time> instead of stopping")
	fs.Parse(args)
	if fs.NArg() > 0 {
		return fmt.Errorf("restore: unexpected argument %q", fs.Arg(0))
	}
	if *target == "" || (*list == (*snapshot != "")) {
		fs.Usage()
		return errors.New("restore needs -target and either -list or -snapshot")
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	if !*list {
		if running := runningServices(ctx); len(running) > 0 {
			return fmt.Errorf("restore: stop the services first: systemctl stop %s", strings.Join(running, " "))
		}
	}
	key, err := readRecoveryKey(*keyFile)
	if err != nil {
		return err
	}
	store, closeStore, err := openTarget(ctx, *target)
	if err != nil {
		return err
	}
	defer closeStore()
	r, err := backuprepo.Open(ctx, store, key, backuprepo.Options{})
	if err != nil {
		return err
	}
	if *list {
		return listSnapshots(ctx, os.Stdout, r)
	}

	id := *snapshot
	if id == "latest" {
		snaps, err := r.Snapshots(ctx)
		if err != nil {
			return err
		}
		if len(snaps) == 0 {
			return errors.New("restore: the target holds no snapshots")
		}
		id = snaps[0].ID
	}
	layout := backup.Layout{
		Data: *dataDir, Mail: *mailData, CaddyStorage: *caddyStorage,
		DataUser: "ownpanel", MailUser: "ownpanel-mail", CaddyUser: "caddy",
	}
	if _, err := os.Stat(filepath.Dir(*caddyStorage)); err != nil {
		// As in the backup: without Caddy's directory, its storage is in the
		// data directory (a server from before it moved, or a development setup).
		layout.CaddyStorage = filepath.Join(*dataDir, backup.CaddyDir)
		layout.CaddyUser = layout.DataUser
	}
	fmt.Fprintf(os.Stderr, "Restoring snapshot %s\n", id)
	start := time.Now()
	last := start
	rep, err := backup.RestoreTarget(ctx, r, id, layout, backup.TargetRestoreOptions{
		MoveAside: *moveAside,
		NoMail:    *noMail,
		Chown:     os.Geteuid() == 0,
		Progress: func(p backuprepo.RestoreProgress) {
			if now := time.Now(); now.Sub(last) >= 2*time.Second {
				last = now
				fmt.Fprintf(os.Stderr, "  %d files, %s\n", p.Files, size(p.Bytes))
			}
		},
	})
	for _, p := range rep.Moved {
		fmt.Fprintf(os.Stderr, "Moved aside: %s\n", p)
	}
	for _, p := range rep.Removed {
		fmt.Fprintf(os.Stderr, "Removed stale %s\n", p)
	}
	if err != nil {
		if rep.Files+rep.Dirs+rep.Links > 0 {
			fmt.Fprintf(os.Stderr, "The restore stopped after %d files; what it wrote is still there.\n", rep.Files)
		}
		return err
	}
	if len(rep.Skipped) > 0 {
		fmt.Fprintf(os.Stderr, "Not restored: %s\n", strings.Join(rep.Skipped, ", "))
	}
	fmt.Fprintf(os.Stderr, "Restored %s: %d files, %d folders, %d links, %s in %s.\n",
		strings.Join(rep.Parts, ", "), rep.Files, rep.Dirs, rep.Links, size(rep.Bytes), time.Since(start).Round(time.Second))
	fmt.Fprintf(os.Stderr, "Start the services: systemctl start %s\n", strings.Join(reversed(services), " "))
	return nil
}

func listSnapshots(ctx context.Context, w io.Writer, r *backuprepo.Repo) error {
	snaps, err := r.Snapshots(ctx)
	if err != nil {
		return err
	}
	if len(snaps) == 0 {
		fmt.Fprintln(w, "The target holds no snapshots.")
		return nil
	}
	tw := tabwriter.NewWriter(w, 0, 0, 2, ' ', 0)
	fmt.Fprintln(tw, "SNAPSHOT\tTIME (UTC)\tHOST\tPARTS\tFILES\tSIZE")
	for _, si := range snaps {
		s, err := r.Snapshot(ctx, si.ID)
		if err != nil {
			fmt.Fprintf(tw, "%s\t%s\t\tcannot be read: %v\t\t\n", si.ID, si.Time.Format(time.DateTime), err)
			continue
		}
		fmt.Fprintf(tw, "%s\t%s\t%s\t%s\t%d\t%s\n", s.ID, s.Time.UTC().Format(time.DateTime), s.Host,
			strings.Join(s.Parts, ","), s.Files, size(s.Bytes))
	}
	return tw.Flush()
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

// readRecoveryKey reads the key from file, else from the terminal without
// echo, else the first line of standard input. Never from a flag: flags end
// up in the shell history and the process list.
func readRecoveryKey(file string) (backuprepo.RecoveryKey, error) {
	var text string
	switch {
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
		line, err := bufio.NewReader(io.LimitReader(os.Stdin, 4<<10)).ReadString('\n')
		if hidden {
			on := exec.Command("stty", "echo")
			on.Stdin = os.Stdin
			on.Run()
		}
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
