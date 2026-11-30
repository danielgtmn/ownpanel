package main

import (
	"bytes"
	"context"
	"encoding/base64"
	"errors"
	"flag"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/signal"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"time"

	"github.com/danielgtmn/ownpanel/internal/apps"
	"github.com/danielgtmn/ownpanel/internal/backup"
	backuprepo "github.com/danielgtmn/ownpanel/internal/backup/repo"
	"github.com/danielgtmn/ownpanel/internal/backup/target"
	"github.com/danielgtmn/ownpanel/internal/backup/worker"
	"github.com/danielgtmn/panzerschrank"
)

// Backups to a target (S3, SFTP, a local directory) from the command line:
//
//	ownpaneld backup-target init|run|list|prune|check|forget [flags]
//
// Run as root, the work is split like `ownpaneld backup`: the parts are
// read by children running as the owners of the data and only passed on as
// streams, and everything that talks to the target (encrypting, uploading,
// listing) happens in a child running as the unprivileged user
// ownpanel-backup (backuptarget_child.go). Root reads the settings and the
// stored recovery key and pipes them, and the parts, into that child; it
// never talks to the network itself.

const (
	// backupUser runs the part that talks to the target (install.sh makes it).
	backupUser = "ownpanel-backup"
	// defaultBackupCache is the local cache of that user (see backuprepo.Options).
	defaultBackupCache = "/var/lib/ownpanel-backup/cache"
	// defaultRecoveryKeyFile holds the recovery key, sealed with the
	// panel's secret.key, so scheduled runs can open the target.
	defaultRecoveryKeyFile = "/etc/ownpanel/backup-target.key"
	// recoveryKeyPurpose seals that file; part of the stored format, never
	// change it.
	recoveryKeyPurpose = "ownpanel/backup-target/recovery-key"
	// recoveryKeyEnv, if set, gives the recovery key instead of the file
	// (for a target whose key file is not on this server).
	recoveryKeyEnv = "OWNPANEL_BACKUP_RECOVERY_KEY"
	// backupReadCommand writes a file or a folder (as a tar stream) to
	// stdout; run as the owner of the data.
	backupReadCommand = "backup-read"
)

const backupTargetUsage = `usage: ownpaneld backup-target <command> [flags]

commands:
  init    set up an empty target and print its recovery key (once)
  run     back up this server to the target
  list    list the backups on the target
  prune   remove old backups by a retention rule
  check   check that every backup on the target is complete
  forget  remove one backup that cannot be read any more (its id as argument)

Run "ownpaneld backup-target <command> -h" for the flags of a command.`

func runBackupTarget(args []string) error {
	if len(args) == 0 || strings.HasPrefix(args[0], "-") {
		fmt.Fprintln(os.Stderr, backupTargetUsage)
		return errors.New("backup-target needs a command")
	}
	op, args := args[0], args[1:]
	switch op {
	case "init", "run", "list", "prune", "check", "forget":
	case "help":
		fmt.Fprintln(os.Stderr, backupTargetUsage)
		return nil
	default:
		fmt.Fprintln(os.Stderr, backupTargetUsage)
		return fmt.Errorf("unknown backup-target command %q", op)
	}
	fl := flag.NewFlagSet("backup-target "+op, flag.ExitOnError)
	targetFile := fl.String("target", target.DefaultFile, "settings of the target (mode 0600); "+target.EnvPrefix+"* variables override them")
	keyFile := fl.String("key-file", defaultRecoveryKeyFile, "the recovery key, sealed with the data directory's secret.key ("+recoveryKeyEnv+" overrides it)")
	dataDir := fl.String("data", "./data", "data directory of the daemon")
	defCache := ""
	if os.Geteuid() == 0 {
		defCache = defaultBackupCache
	}
	cacheDir := fl.String("cache", defCache, "local cache that saves reading unchanged files again (\"\": none)")
	var (
		mailData, caddyStorage   *string
		noMail, dryRun, readData *bool
		policy                   backuprepo.Policy
		parts                    = checkedList{valid: func(s string) bool { return slices.Contains(worker.AllParts, s) }, what: "a part (" + strings.Join(worker.AllParts, ", ") + ")"}
		excludeSites             = checkedList{valid: worker.ValidSiteName, what: "a site name"}
		excludeMailboxes         = checkedList{valid: worker.ValidStorageID, what: "a mailbox's storage id (32 hex digits)"}
	)
	switch op {
	case "run":
		mailData = fl.String("mail-data", "/var/lib/ownpanel-mail", "data directory of the mail service (skipped if it does not exist)")
		caddyStorage = fl.String("caddy-storage", defaultCaddyStorage, "Caddy's certificate storage; if it does not exist, caddy in the data directory")
		noMail = fl.Bool("no-mail", false, "leave the stored mail out")
		fl.Var(&parts, "parts", "what to back up, separated by commas: "+strings.Join(worker.AllParts, ", ")+" (default: all; panel is always backed up)")
		fl.Var(&excludeSites, "exclude-site", "leave this site's files out (repeat it, or separate names by commas)")
		fl.Var(&excludeMailboxes, "exclude-mailbox", "leave the messages, calendars and contacts of the mailbox with this storage id out (repeat it, or separate ids by commas)")
	case "prune":
		fl.IntVar(&policy.Last, "keep-last", 0, "keep the newest n backups")
		fl.IntVar(&policy.Daily, "keep-daily", 7, "keep the newest backup of each of the last n days")
		fl.IntVar(&policy.Weekly, "keep-weekly", 4, "keep the newest backup of each of the last n weeks")
		fl.IntVar(&policy.Monthly, "keep-monthly", 6, "keep the newest backup of each of the last n months")
		dryRun = fl.Bool("dry-run", false, "only show what would be removed")
	case "check":
		readData = fl.Bool("read-data", false, "download and verify every piece (slow, reads the whole target)")
	}
	fl.Parse(args)
	var forgetID string
	if op == "forget" {
		if fl.NArg() != 1 {
			return errors.New("forget needs the id of one backup (see \"backup-target list\")")
		}
		forgetID = fl.Arg(0)
	} else if fl.NArg() > 0 {
		return fmt.Errorf("unexpected argument %q", fl.Arg(0))
	}

	cfg, err := loadTarget(*targetFile)
	if err != nil {
		return err
	}
	// The children run in sessions of their own, so Ctrl-C reaches only us;
	// ending ctx stops them.
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	req := targetRequest{Op: op, Target: cfg, CacheDir: *cacheDir}
	var key backuprepo.RecoveryKey
	var box *panzerschrank.Box
	if op == "init" {
		if _, err := os.Lstat(*keyFile); err == nil {
			return fmt.Errorf("%s exists: a target was set up already (move it away to set up a new one)", *keyFile)
		}
		if box, err = panelBox(ctx, *dataDir); err != nil {
			return err
		}
		key = backuprepo.NewRecoveryKey()
	} else if key, err = recoveryKey(ctx, *keyFile, *dataDir); err != nil {
		return err
	}
	req.Key = key.Reveal()

	var src []sourcePart
	switch op {
	case "run":
		sel, err := selectionOf(parts.values, *noMail, excludeSites.values, excludeMailboxes.values)
		if err != nil {
			return err
		}
		if src, err = backupParts(ctx, *dataDir, *mailData, *caddyStorage, sel); err != nil {
			return err
		}
		for _, p := range src {
			req.Parts = append(req.Parts, partSpec{Name: p.name, File: p.file})
		}
	case "prune":
		req.Policy, req.DryRun = policy, *dryRun
	case "check":
		req.ReadData = *readData
	case "forget":
		req.ID = forgetID
	}

	fmt.Fprintf(os.Stderr, "Target: %s\n", cfg)
	if op == "init" {
		return runInit(ctx, req, key, *keyFile, box, runTargetChild)
	}
	resp, err := runTargetChild(ctx, req, src)
	if err != nil {
		return err
	}
	return printResponse(os.Stdout, op, resp)
}

// loadTarget reads and checks the target settings.
func loadTarget(file string) (target.Config, error) {
	cfg, err := target.Load(file)
	if err != nil {
		return target.Config{}, fmt.Errorf("target settings: %w", err)
	}
	if err := cfg.ApplyEnv(os.Getenv); err != nil {
		return target.Config{}, err
	}
	if err := cfg.Validate(); err != nil {
		return target.Config{}, err
	}
	return cfg, nil
}

// runInit sets up the target. The sealed recovery key is stored first
// (never over an existing file), so the key is not lost when the child sets
// the target up but its answer does not arrive. The file is removed again
// only when the target cannot have been set up: the child did not start,
// or it failed before anything was written (connecting, a target that is
// set up already). After any other error the config may be stored on the
// target, so the file stays and the key is shown.
func runInit(ctx context.Context, req targetRequest, key backuprepo.RecoveryKey, keyFile string, box *panzerschrank.Box,
	runChild func(context.Context, targetRequest, []sourcePart) (targetResponse, error)) error {
	if err := writeRecoveryKey(key, keyFile, box); err != nil {
		return fmt.Errorf("store the recovery key in %s: %w", keyFile, err)
	}
	resp, err := runChild(ctx, req, nil)
	var notStarted notStartedError
	switch {
	case resp.TargetID != "":
		// Set up, even if the child did not end cleanly.
		fmt.Printf("The target is set up (id %s).\n", clean(resp.TargetID))
	case resp.NothingWritten || errors.As(err, &notStarted):
		// The target was not set up, or the child never ran.
		if err == nil {
			err = errors.New("the backup process gave no result")
		}
		if rerr := os.Remove(keyFile); rerr != nil {
			return fmt.Errorf("%w (and %s could not be removed: %v)", err, keyFile, rerr)
		}
		return err
	default:
		// A failure while writing, or no answer: the target may be set up.
		fmt.Printf("It is not known whether the target was set up (%v).\nIf it was, this is its recovery key.\n", err)
	}
	fmt.Printf(`
Recovery key:

    %s

Write it down and keep it somewhere other than this server: without it,
nobody can read the backups, also not you. It is not shown again.

This server keeps it sealed with its secret key in %s for later runs.
`, key.Reveal(), keyFile)
	if resp.TargetID == "" {
		return fmt.Errorf("setting up the target: %w (to try again, move %s away first)", err, keyFile)
	}
	return nil
}

// panelBox opens the panel's secret.key without creating it. Run as root,
// the key is read by a child running as the owner of the data directory.
func panelBox(ctx context.Context, dataDir string) (*panzerschrank.Box, error) {
	file := filepath.Join(dataDir, panzerschrank.KeyFile)
	if _, err := os.Lstat(file); errors.Is(err, fs.ErrNotExist) {
		return nil, fmt.Errorf("%s does not exist: start the panel once first (or check -data)", file)
	}
	var buf bytes.Buffer
	if err := readAsOwner(ctx, &limitWriter{w: &buf, n: 64}, dataDir, file, "", nil); err != nil {
		return nil, fmt.Errorf("read %s: %w", file, err)
	}
	if buf.Len() != panzerschrank.KeySize {
		return nil, fmt.Errorf("%s is not a key file", file)
	}
	return panzerschrank.New(buf.Bytes())
}

func writeRecoveryKey(key backuprepo.RecoveryKey, keyFile string, box *panzerschrank.Box) error {
	sealed := base64.StdEncoding.EncodeToString(box.Seal([]byte(key.Reveal()), recoveryKeyPurpose)) + "\n"
	f, err := os.OpenFile(keyFile, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return err
	}
	if _, err := f.WriteString(sealed); err != nil {
		f.Close()
		os.Remove(keyFile)
		return err
	}
	if err := f.Close(); err != nil {
		os.Remove(keyFile)
		return err
	}
	return nil
}

// recoveryKey returns the key from the environment, or from the sealed file.
func recoveryKey(ctx context.Context, keyFile, dataDir string) (backuprepo.RecoveryKey, error) {
	if s := os.Getenv(recoveryKeyEnv); s != "" {
		k, err := backuprepo.ParseRecoveryKey(s)
		if err != nil {
			return backuprepo.RecoveryKey{}, fmt.Errorf("%s: %w", recoveryKeyEnv, err)
		}
		return k, nil
	}
	f, err := os.Open(keyFile)
	if errors.Is(err, fs.ErrNotExist) {
		return backuprepo.RecoveryKey{}, fmt.Errorf("%s does not exist: set the target up with \"backup-target init\", or give the recovery key in %s", keyFile, recoveryKeyEnv)
	}
	if err != nil {
		return backuprepo.RecoveryKey{}, err
	}
	defer f.Close()
	data, err := io.ReadAll(io.LimitReader(f, 4096))
	if err != nil {
		return backuprepo.RecoveryKey{}, err
	}
	sealed, err := base64.StdEncoding.Strict().DecodeString(strings.TrimSpace(string(data)))
	if err != nil {
		return backuprepo.RecoveryKey{}, fmt.Errorf("%s is damaged", keyFile)
	}
	box, err := panelBox(ctx, dataDir)
	if err != nil {
		return backuprepo.RecoveryKey{}, err
	}
	plain, err := box.Open(sealed, recoveryKeyPurpose)
	if err != nil {
		return backuprepo.RecoveryKey{}, fmt.Errorf("%s does not open with %s (another server's key?)", keyFile, filepath.Join(dataDir, panzerschrank.KeyFile))
	}
	k, err := backuprepo.ParseRecoveryKey(string(plain))
	clear(plain)
	if err != nil {
		return backuprepo.RecoveryKey{}, fmt.Errorf("%s is damaged", keyFile)
	}
	return k, nil
}

// sourcePart is one part of a backup and how to read it.
type sourcePart struct {
	name  string
	file  bool
	write func(w io.Writer) error
}

// backupParts returns the parts `ownpaneld backup` would archive, as far as
// sel holds them (the database and secret.key always), each read as the
// owner of its data when we run as root. The sites and mailboxes sel
// leaves out are left out by the children that read them.
func backupParts(ctx context.Context, dataDir, mailData, caddyStorage string, sel partSelection) ([]sourcePart, error) {
	if err := checkExcept(sel.excludeSites, worker.ValidSiteName, "site name"); err != nil {
		return nil, err
	}
	if err := checkExcept(sel.excludeMailboxes, worker.ValidStorageID, "mailbox storage id"); err != nil {
		return nil, err
	}
	var parts []sourcePart
	db, err := dbSource(ctx, dataDir)
	if err != nil {
		return nil, err
	}
	if db == nil {
		db = func(w io.Writer) error { return backup.WriteDB(w, dataDir) }
	}
	parts = append(parts, sourcePart{name: backup.DBFile, file: true, write: db})

	keyFile := filepath.Join(dataDir, panzerschrank.KeyFile)
	if fi, err := os.Lstat(keyFile); err == nil && fi.Mode().IsRegular() {
		parts = append(parts, sourcePart{name: panzerschrank.KeyFile, file: true, write: func(w io.Writer) error {
			return readAsOwner(ctx, w, dataDir, keyFile, "", nil)
		}})
	}
	caddyDir := filepath.Join(dataDir, backup.CaddyDir)
	if fi, err := os.Lstat(caddyStorage); err == nil && fi.IsDir() {
		caddyDir = caddyStorage
	}
	trees := []struct {
		name, dir, part string
		except          []string
	}{
		{"sites", filepath.Join(dataDir, "sites"), worker.PartSites, sel.excludeSites},
		{backup.CaddyDir, caddyDir, worker.PartCertificates, nil},
		{"mail-tls", filepath.Join(dataDir, "mail-tls"), worker.PartCertificates, nil},
	}
	for _, t := range trees {
		if !sel.has(t.part) {
			continue
		}
		if fi, err := os.Lstat(t.dir); err != nil || !fi.IsDir() {
			continue
		}
		parts = append(parts, sourcePart{name: t.name, write: func(w io.Writer) error {
			return readAsOwner(ctx, w, t.dir, t.dir, t.name, t.except)
		}})
	}
	if sel.has(worker.PartSites) {
		// The data of the apps (#147), with the sites; the apps' sites
		// left out of backups leave their data out too.
		src, err := appDataSource(apps.DefaultSocket)
		switch {
		case err != nil:
			fmt.Fprintf(os.Stderr, "Warning: %v\n", err)
		case src != nil:
			parts = append(parts, appDataPart(ctx, src, sel.excludeSites))
		}
		// The dumps of the databases (#241), with the sites as well.
		dbs, err := databaseSource(apps.DefaultSocket)
		switch {
		case err != nil:
			fmt.Fprintf(os.Stderr, "Warning: %v\n", err)
		case dbs != nil:
			parts = append(parts, databasesPart(ctx, dbs))
		}
	}
	if sel.has(worker.PartMail) {
		mail, err := mailSource(ctx, mailData, sel.excludeMailboxes)
		if err != nil {
			return nil, err
		}
		if mail != nil {
			parts = append(parts, sourcePart{name: backup.MailDir, write: mail})
		}
	}
	return parts, nil
}

// readAsOwner writes the file path, or with tree set the folder path as a
// tar stream under that name (without the entries directly in it named in
// except, which must be site names), to w; as a child running as the
// owner of owner when we are root, so root never opens files in a
// directory someone else controls.
func readAsOwner(ctx context.Context, w io.Writer, owner, path, tree string, except []string) error {
	fi, err := os.Lstat(owner)
	if err != nil {
		return err
	}
	if err := checkExcept(except, worker.ValidSiteName, "site name"); err != nil {
		return err
	}
	args := []string{backupReadCommand, "-path", path}
	if tree != "" {
		args = append(args, "-tree", tree)
	}
	for _, e := range except {
		args = append(args, "-except", e)
	}
	run, err := asOwner(ctx, fi, "reading "+path+" as its owner", args...)
	if err != nil {
		return err
	}
	if run != nil {
		return run(w)
	}
	return readPath(w, path, tree, except)
}

func runBackupRead(args []string) error {
	fl := flag.NewFlagSet(backupReadCommand, flag.ExitOnError)
	path := fl.String("path", "", "file or folder to write")
	tree := fl.String("tree", "", "write the folder as a tar stream under this name")
	except := checkedList{valid: worker.ValidSiteName, what: "a site name"}
	fl.Var(&except, "except", "with -tree, leave out this entry directly in the folder (a site name; repeat it for more)")
	fl.Parse(args)
	if *path == "" {
		return errors.New("needs -path")
	}
	if len(except.values) > 0 && *tree == "" {
		return errors.New("-except needs -tree")
	}
	return readPath(os.Stdout, *path, *tree, except.values)
}

// readPath writes a regular file (not following a link) or a folder as a
// tar stream, without the entries directly in it named in except.
func readPath(w io.Writer, path, tree string, except []string) error {
	if tree != "" {
		return backup.WriteTreeExcept(w, path, tree, except)
	}
	f, err := os.OpenFile(path, os.O_RDONLY|syscall.O_NOFOLLOW, 0)
	if err != nil {
		return err
	}
	defer f.Close()
	fi, err := f.Stat()
	if err != nil {
		return err
	}
	if !fi.Mode().IsRegular() {
		return fmt.Errorf("%s is not a regular file", path)
	}
	_, err = io.Copy(w, f)
	return err
}

// limitWriter fails once more than n bytes are written.
type limitWriter struct {
	w io.Writer
	n int64
}

func (l *limitWriter) Write(p []byte) (int, error) {
	if int64(len(p)) > l.n {
		return 0, errors.New("too much data")
	}
	l.n -= int64(len(p))
	return l.w.Write(p)
}

// printResponse shows the result of list, prune and check. Everything in
// resp comes from the child that talked to the network and is cleaned of
// control characters before it is printed.
func printResponse(w io.Writer, op string, resp targetResponse) error {
	switch op {
	case "run":
		s := resp.Backup
		if s == nil {
			return errors.New("no result from the backup")
		}
		fmt.Fprintf(os.Stderr, "Backup %s done in %s: %d files, %s; new: %s in %d pieces, uploaded %s",
			clean(s.SnapshotID), s.Duration.Round(time.Second), s.Files, size(s.Bytes), size(s.NewBytes), s.NewObjects, size(s.Uploaded))
		if s.CachedFiles > 0 {
			fmt.Fprintf(os.Stderr, "; %d files unchanged since the last run", s.CachedFiles)
		}
		fmt.Fprintln(os.Stderr)
		printSkipped(os.Stderr, s.Skipped, s.SkippedFirst)
		fmt.Fprintln(w, clean(s.SnapshotID))
	case "list":
		if len(resp.Snapshots) == 0 {
			fmt.Fprintln(os.Stderr, "No backups on the target yet.")
			return nil
		}
		fmt.Fprintf(w, "%-34s  %-20s  %-16s  %8s  %10s  %s\n", "ID", "TIME (UTC)", "HOST", "FILES", "SIZE", "PARTS")
		for _, s := range resp.Snapshots {
			if s.Error != "" {
				fmt.Fprintf(w, "%-34s  %-20s  unreadable: %s\n", clean(s.ID), s.Time.UTC().Format("2006-01-02 15:04:05"), clean(s.Error))
				continue
			}
			fmt.Fprintf(w, "%-34s  %-20s  %-16s  %8d  %10s  %s\n", clean(s.ID), s.Time.UTC().Format("2006-01-02 15:04:05"),
				clean(s.Host), s.Files, size(s.Bytes), clean(strings.Join(s.Parts, " ")))
		}
	case "prune":
		p := resp.Prune
		if p == nil {
			return errors.New("no result from the clean-up")
		}
		verb := "Removed"
		if resp.DryRun {
			verb = "Would remove"
		}
		for _, s := range p.Removed {
			fmt.Fprintf(w, "%s %s\n", strings.ToLower(verb[:1])+verb[1:], clean(s.ID))
		}
		fmt.Fprintf(os.Stderr, "%s %d backups and %d unused pieces (%s); kept %d backups.\n",
			verb, len(p.Removed), p.DeletedObjects, size(p.DeletedBytes), len(p.Kept))
	case "forget":
		fmt.Fprintf(os.Stderr, "Removed backup %s; the next prune deletes the pieces no other backup uses.\n", clean(resp.Forgot))
	case "check":
		c := resp.Check
		if c == nil {
			return errors.New("no result from the check")
		}
		for _, p := range c.Problems {
			fmt.Fprintln(w, "problem:", clean(p))
		}
		fmt.Fprintf(os.Stderr, "%d backups, %d pieces in use, %d unused (removed by the next prune).\n", c.Snapshots, c.Objects, c.Unused)
		if len(c.Problems) > 0 {
			return fmt.Errorf("the check found %d problems", len(c.Problems))
		}
		fmt.Fprintln(os.Stderr, "No problems found.")
	}
	return nil
}

// printSkipped lists the files a backup left out. Names are quoted (%q),
// so any bytes in them are shown escaped and cannot steer the terminal.
func printSkipped(w io.Writer, n int64, first []backuprepo.SkippedEntry) {
	if n <= 0 {
		return
	}
	fmt.Fprintf(w, "Left out %d files that could not be read (the rest of the backup is complete):\n", n)
	for _, e := range first {
		fmt.Fprintf(w, "  %q: %s\n", e.Path, clean(e.Reason))
	}
	if more := n - int64(len(first)); more > 0 {
		fmt.Fprintf(w, "  … and %d more\n", more)
	}
}

// clean replaces control characters, so text from the network cannot
// steer the terminal, and cuts it to a sane length.
func clean(s string) string {
	if len(s) > 2000 {
		s = s[:2000] + "…"
	}
	return strings.Map(func(r rune) rune {
		if r < 0x20 || r == 0x7f || (r >= 0x80 && r < 0xa0) {
			return '?'
		}
		return r
	}, s)
}

func size(n int64) string {
	const unit = 1024
	if n < unit {
		return fmt.Sprintf("%d B", n)
	}
	div, exp := int64(unit), 0
	for m := n / unit; m >= unit; m /= unit {
		div *= unit
		exp++
	}
	return fmt.Sprintf("%.1f %ciB", float64(n)/float64(div), "KMGTPE"[exp])
}
