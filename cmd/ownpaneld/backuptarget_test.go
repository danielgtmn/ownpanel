package main

import (
	"archive/tar"
	"bytes"
	"context"
	"errors"
	"io"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"regexp"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/danielgtmn/depot/local"
	"github.com/danielgtmn/ownpanel/internal/backup"
	backuprepo "github.com/danielgtmn/ownpanel/internal/backup/repo"
	"github.com/danielgtmn/ownpanel/internal/backup/target"
	"github.com/danielgtmn/ownpanel/internal/mail/storage"
	"github.com/danielgtmn/ownpanel/internal/store"
	"github.com/danielgtmn/panzerschrank"
)

// TestMain lets the test binary stand in for ownpaneld: started with a
// command (as backup-target starts its child, or as the tests below start
// the command line), it runs main.
func TestMain(m *testing.M) {
	if len(os.Args) > 1 && os.Args[1] == endlessChild {
		// A backup process that ignores being stopped and sends forever.
		signal.Ignore(syscall.SIGTERM)
		buf := make([]byte, 64<<10)
		for {
			if _, err := os.Stdout.Write(buf); err != nil {
				os.Exit(1)
			}
		}
	}
	if len(os.Args) > 1 && os.Args[1] == holdingChild {
		// A backup process that leaves a process of its own behind, in a
		// session of its own, holding stdout open, and sends nothing.
		hold := exec.Command(os.Args[0], holdingGrandchild)
		hold.Stdout = os.Stdout
		hold.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
		if err := hold.Start(); err != nil {
			os.Exit(1)
		}
		select {}
	}
	if len(os.Args) > 1 && os.Args[1] == holdingGrandchild {
		time.Sleep(20 * time.Second)
		os.Exit(0)
	}
	if len(os.Args) > 1 && !strings.HasPrefix(os.Args[1], "-") {
		main()
		os.Exit(0)
	}
	os.Exit(m.Run())
}

const (
	endlessChild      = "test-endless-child"
	holdingChild      = "test-holding-child"
	holdingGrandchild = "test-holding-grandchild"
)

type cli struct {
	t   *testing.T
	env []string
}

// run starts the test binary as ownpaneld with args.
func (c cli) run(args ...string) (stdout, stderr string, err error) {
	c.t.Helper()
	cmd := exec.Command(os.Args[0], args...)
	cmd.Env = append(os.Environ(), c.env...)
	var out, errb bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &errb
	err = cmd.Run()
	return out.String(), errb.String(), err
}

func (c cli) must(args ...string) (string, string) {
	c.t.Helper()
	out, errOut, err := c.run(args...)
	if err != nil {
		c.t.Fatalf("%v: %v\nstdout:\n%s\nstderr:\n%s", args, err, out, errOut)
	}
	return out, errOut
}

var recoveryKeyPattern = regexp.MustCompile(`[A-Z2-7]{5}(-[A-Z2-7]{1,5}){10}`)

// The whole command line against a local directory: set up, back up twice
// (the second run sends almost nothing), list, check, prune, and the backup
// restores to what was on the server.
func TestBackupTargetCommandLine(t *testing.T) {
	ctx := context.Background()
	data, mailDir, caddyDir, targetDir, etc := t.TempDir(), t.TempDir(), t.TempDir(), t.TempDir(), t.TempDir()

	st, err := store.Open(filepath.Join(data, backup.DBFile))
	if err != nil {
		t.Fatal(err)
	}
	st.Close()
	panelKey, err := panzerschrank.LoadOrCreateKey(filepath.Join(data, panzerschrank.KeyFile))
	if err != nil {
		t.Fatal(err)
	}
	release := filepath.Join(data, "sites", "blog", "releases", "1")
	writeFile(t, filepath.Join(release, "index.html"), "<h1>blog</h1>")
	if err := os.Symlink("releases/1", filepath.Join(data, "sites", "blog", "current")); err != nil {
		t.Fatal(err)
	}
	writeFile(t, filepath.Join(data, "mail-tls", "cert.pem"), "CERT")
	writeFile(t, filepath.Join(caddyDir, "certificates", "a.crt"), "CADDY CERT")
	ms, err := storage.Open(mailDir, storage.Options{})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := ms.Append(ctx, "0123456789abcdef0123456789abcdef", storage.Inbox, strings.NewReader("Subject: hi\r\n\r\nbody\r\n"), storage.AppendOptions{}); err != nil {
		t.Fatal(err)
	}
	ms.Close()

	// Older than the cache's racy window, so the second run may use it: the
	// modification time is set back, the change time (which Chtimes sets to
	// now) has to age.
	old := time.Now().Add(-time.Hour)
	for _, dir := range []string{data, mailDir, caddyDir} {
		filepath.WalkDir(dir, func(p string, d os.DirEntry, err error) error {
			if err == nil && d.Type().IsRegular() {
				os.Chtimes(p, old, old)
			}
			return nil
		})
	}
	time.Sleep(2100 * time.Millisecond)

	conf := filepath.Join(etc, "backup-target.json")
	if err := os.WriteFile(conf, []byte(`{"type": "local", "dir": "`+targetDir+`"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	keyFile := filepath.Join(etc, "backup-target.key")
	c := cli{t: t}
	common := []string{"-target", conf, "-key-file", keyFile, "-data", data}
	cmd := func(op string, extra ...string) []string {
		return append(append([]string{"backup-target", op}, common...), extra...)
	}
	runFlags := []string{"-mail-data", mailDir, "-caddy-storage", caddyDir, "-cache", filepath.Join(etc, "cache")}

	out, _ := c.must(cmd("init")...)
	printed := recoveryKeyPattern.FindString(out)
	key, err := backuprepo.ParseRecoveryKey(printed)
	if err != nil {
		t.Fatalf("no recovery key in the output of init:\n%s", out)
	}
	sealed, err := os.ReadFile(keyFile)
	if err != nil {
		t.Fatal(err)
	}
	if fi, _ := os.Stat(keyFile); fi.Mode().Perm() != 0o600 {
		t.Errorf("key file mode %v", fi.Mode().Perm())
	}
	if strings.Contains(string(sealed), printed) || strings.Contains(strings.ReplaceAll(string(sealed), "-", ""), strings.ReplaceAll(printed, "-", "")) {
		t.Fatal("the recovery key is stored readable")
	}
	if _, _, err := c.run(cmd("init")...); err == nil {
		t.Fatal("a second init succeeded")
	}

	out1, err1 := c.must(cmd("run", runFlags...)...)
	objects1 := countFiles(t, filepath.Join(targetDir, "objects"))
	out2, err2 := c.must(cmd("run", runFlags...)...)
	objects2 := countFiles(t, filepath.Join(targetDir, "objects"))
	// The second run uploads no file again; only the pages of the parts
	// whose entries changed (the databases are read anew each time) are new,
	// at most one per part here.
	if objects1 == 0 || objects2-objects1 > 6 {
		t.Errorf("objects after the first run %d, after the second %d", objects1, objects2)
	}
	for _, s := range []string{out1, err1, out2, err2} {
		if strings.Contains(s, printed) {
			t.Fatal("the recovery key appears in the output of run")
		}
	}
	// Every file of the folders and the mail carries the identity records
	// the cache needs: the page, the two certificates and the message.
	if m := regexp.MustCompile(`(\d+) files unchanged since the last run`).FindStringSubmatch(err2); m == nil || m[1] != "4" {
		t.Errorf("second run did not use the cache for every unchanged file:\n%s", err2)
	}
	id1, id2 := strings.TrimSpace(out1), strings.TrimSpace(out2)

	list, _ := c.must(cmd("list")...)
	if !strings.Contains(list, id1) || !strings.Contains(list, id2) || !strings.Contains(list, "mail") {
		t.Errorf("list:\n%s", list)
	}
	c.must(cmd("check")...)
	c.must(cmd("check", "-read-data")...)

	// Restore the newest snapshot and compare.
	s, err := local.New(targetDir)
	if err != nil {
		t.Fatal(err)
	}
	r, err := backuprepo.Open(ctx, s, key, backuprepo.Options{})
	if err != nil {
		t.Fatal(err)
	}
	var tarOut bytes.Buffer
	if _, err := r.RestoreTar(ctx, id2, &tarOut, backuprepo.RestoreOptions{}); err != nil {
		t.Fatal(err)
	}
	got := readTar(t, &tarOut)
	for name, want := range map[string]string{
		"sites/blog/releases/1/index.html": "<h1>blog</h1>",
		"sites/blog/current":               "-> releases/1",
		"mail-tls/cert.pem":                "CERT",
		"caddy/certificates/a.crt":         "CADDY CERT",
		"secret.key":                       string(panelKey),
	} {
		if got[name] != want {
			t.Errorf("%s: got %q, want %q", name, got[name], want)
		}
	}
	if !strings.HasPrefix(got[backup.DBFile], "SQLite format 3\x00") {
		t.Error("no database in the backup")
	}
	if _, ok := got["mail/mail.db"]; !ok {
		t.Errorf("no mail index in the backup: %v", keys(got))
	}

	// -no-mail leaves the mail out. A special file is left out and named.
	if err := syscall.Mkfifo(filepath.Join(release, "pipe"), 0o600); err != nil {
		t.Fatal(err)
	}
	out3, err3 := c.must(cmd("run", append(runFlags, "-no-mail")...)...)
	if !strings.Contains(err3, "Left out 1 files") || !strings.Contains(err3, `"sites/blog/releases/1/pipe"`) {
		t.Errorf("skipped file not reported:\n%s", err3)
	}
	snap, err := r.Snapshot(ctx, strings.TrimSpace(out3))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(strings.Join(snap.Parts, " "), "mail ") || strings.HasSuffix(strings.Join(snap.Parts, " "), " mail") {
		t.Errorf("parts with -no-mail: %v", snap.Parts)
	}

	// Only some parts, one site and one mailbox left out: neither is in
	// the backup, nor reported as left out.
	os.Remove(filepath.Join(release, "pipe"))
	writeFile(t, filepath.Join(data, "sites", "shop", "releases", "1", "index.html"), "<h1>shop</h1>")
	out4, err4 := c.must(cmd("run", append(runFlags, "-parts", "mail", "-exclude-site", "blog", "-exclude-mailbox", "0123456789abcdef0123456789abcdef")...)...)
	if strings.Contains(err4, "Left out") {
		t.Errorf("left-out site or mailbox reported:\n%s", err4)
	}
	snap, err = r.Snapshot(ctx, strings.TrimSpace(out4))
	if err != nil {
		t.Fatal(err)
	}
	if got := strings.Join(snap.Parts, " "); got != "ownpanel.db secret.key mail" {
		t.Errorf("parts with -parts mail: %s", got)
	}
	tarOut.Reset()
	if _, err := r.RestoreTar(ctx, snap.ID, &tarOut, backuprepo.RestoreOptions{}); err != nil {
		t.Fatal(err)
	}
	for name := range readTar(t, &tarOut) {
		if strings.Contains(name, "0123456789abcdef0123456789abcdef") {
			t.Errorf("left-out mailbox in the backup: %s", name)
		}
	}
	out5, _ := c.must(cmd("run", append(runFlags, "-exclude-site", "blog,nope")...)...)
	tarOut.Reset()
	if _, err := r.RestoreTar(ctx, strings.TrimSpace(out5), &tarOut, backuprepo.RestoreOptions{}); err != nil {
		t.Fatal(err)
	}
	got = readTar(t, &tarOut)
	if got["sites/shop/releases/1/index.html"] != "<h1>shop</h1>" || got["caddy/certificates/a.crt"] != "CADDY CERT" {
		t.Errorf("site or certificates missing: %v", keys(got))
	}
	for name := range got {
		if strings.HasPrefix(name, "sites/blog") {
			t.Errorf("left-out site in the backup: %s", name)
		}
	}
	for _, bad := range [][]string{{"-parts", "photos"}, {"-exclude-site", "../etc"}, {"-exclude-mailbox", "nope"}} {
		if _, errOut, err := c.run(cmd("run", append(runFlags, bad...)...)...); err == nil {
			t.Errorf("%v accepted:\n%s", bad, errOut)
		}
	}
	for _, id := range []string{strings.TrimSpace(out4), strings.TrimSpace(out5)} {
		c.must(cmd("forget", id)...)
	}

	pruneOut, _ := c.must(cmd("prune", "-keep-last", "1", "-keep-daily", "0", "-keep-weekly", "0", "-keep-monthly", "0", "-dry-run")...)
	if strings.Count(pruneOut, "would remove") != 2 {
		t.Errorf("prune -dry-run:\n%s", pruneOut)
	}
	c.must(cmd("prune", "-keep-last", "1", "-keep-daily", "0", "-keep-weekly", "0", "-keep-monthly", "0")...)
	list, _ = c.must(cmd("list")...)
	// The runs may fall into one second, so which one is "newest" is not
	// fixed here; exactly one of them is left.
	left := 0
	for _, id := range []string{id1, id2, strings.TrimSpace(out3)} {
		if strings.Contains(list, id) {
			left++
		}
	}
	if left != 1 {
		t.Errorf("list after prune:\n%s", list)
	}
	c.must(cmd("check", "-read-data")...)

	// forget removes one backup by its id.
	if _, _, err := c.run(cmd("forget")...); err == nil {
		t.Error("forget without an id succeeded")
	}
	for _, id := range []string{id1, id2, strings.TrimSpace(out3)} {
		if strings.Contains(list, id) {
			c.must(cmd("forget", id)...)
		}
	}
	if _, errOut := c.must(cmd("list")...); !strings.Contains(errOut, "No backups") {
		t.Errorf("list after forget:\n%s", errOut)
	}
	c.must(cmd("prune")...)

	// The key from the environment wins; a wrong one does not open.
	wrong := cli{t: t, env: []string{recoveryKeyEnv + "=" + backuprepo.NewRecoveryKey().Reveal()}}
	if _, errOut, err := wrong.run(cmd("list")...); err == nil || !strings.Contains(errOut, "recovery key does not fit") {
		t.Errorf("wrong key: %v\n%s", err, errOut)
	}
	right := cli{t: t, env: []string{recoveryKeyEnv + "=" + strings.ToLower(printed)}}
	right.must("backup-target", "list", "-target", conf, "-key-file", filepath.Join(etc, "missing"))

	// Settings readable by others are refused.
	os.Chmod(conf, 0o644)
	if _, errOut, err := c.run(cmd("list")...); err == nil || !strings.Contains(errOut, "chmod 600") {
		t.Errorf("readable settings: %v\n%s", err, errOut)
	}
}

// A part that fails while it is read stops the backup; no snapshot is
// written. Parts larger than one frame arrive whole.
func TestBackupTargetChildStream(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	cfg := target.Config{Kind: target.Local, Dir: dir}
	key := backuprepo.NewRecoveryKey()
	s, _ := local.New(dir)
	if _, err := backuprepo.Init(ctx, s, key, backuprepo.Options{}); err != nil {
		t.Fatal(err)
	}
	big := bytes.Repeat([]byte("0123456789"), 300_000) // 3 MB, several frames
	serve := func(parts []sourcePart) (targetResponse, error, error) {
		req := targetRequest{Op: "run", Target: cfg, Key: key.Reveal()}
		for _, p := range parts {
			req.Parts = append(req.Parts, partSpec{Name: p.name, File: p.file})
		}
		pr, pw := io.Pipe()
		sendErr := make(chan error, 1)
		go func() {
			err := sendRequest(pw, req, parts)
			pw.CloseWithError(err)
			sendErr <- err
		}()
		resp, err := serveTargetRequest(ctx, pr, io.Discard, io.Discard)
		pr.CloseWithError(errors.New("done"))
		return resp, err, <-sendErr
	}

	resp, err, sendErr := serve([]sourcePart{
		{name: "ownpanel.db", file: true, write: func(w io.Writer) error { _, err := w.Write(big); return err }},
		{name: "sites", write: func(w io.Writer) error {
			tw := tar.NewWriter(w)
			tw.WriteHeader(&tar.Header{Name: "sites/a", Typeflag: tar.TypeReg, Mode: 0o644, Size: 2})
			tw.Write([]byte("hi"))
			return tw.Close()
		}},
	})
	if err != nil || sendErr != nil {
		t.Fatal(err, sendErr)
	}
	r, err := backuprepo.Open(ctx, s, key, backuprepo.Options{})
	if err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	if _, err := r.RestoreTar(ctx, resp.Backup.SnapshotID, &out, backuprepo.RestoreOptions{}); err != nil {
		t.Fatal(err)
	}
	got := readTar(t, &out)
	if got["ownpanel.db"] != string(big) || got["sites/a"] != "hi" {
		t.Fatalf("restored %d bytes of the database, sites/a %q", len(got["ownpanel.db"]), got["sites/a"])
	}

	_, err, sendErr = serve([]sourcePart{
		{name: "ownpanel.db", file: true, write: func(w io.Writer) error {
			w.Write(big[:1000])
			return errors.New("the database copy failed")
		}},
	})
	if err == nil || !strings.Contains(err.Error(), "the database copy failed") || sendErr == nil {
		t.Fatalf("failing part: %v / %v", err, sendErr)
	}
	snaps, _ := r.Snapshots(ctx)
	if len(snaps) != 1 {
		t.Fatalf("%d snapshots after a failed run", len(snaps))
	}
}

func TestClean(t *testing.T) {
	if got := clean("a\x1b[31mb\nc\u009b"); got != "a?[31mb?c?" {
		t.Fatalf("clean: %q", got)
	}
	var b bytes.Buffer
	(&cleanWriter{w: &b}).Write([]byte("x\x1b]0;t\x07\ty\n"))
	if b.String() != "x?]0;t?\ty\n" {
		t.Fatalf("cleanWriter: %q", b.String())
	}
}

func writeFile(t *testing.T, path, content string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
}

func countFiles(t *testing.T, dir string) int {
	t.Helper()
	n := 0
	filepath.WalkDir(dir, func(_ string, d os.DirEntry, err error) error {
		if err == nil && d.Type().IsRegular() {
			n++
		}
		return nil
	})
	return n
}

// readTar returns name → content ("-> target" for links).
func readTar(t *testing.T, r io.Reader) map[string]string {
	t.Helper()
	got := map[string]string{}
	tr := tar.NewReader(r)
	for {
		hdr, err := tr.Next()
		if err == io.EOF {
			return got
		}
		if err != nil {
			t.Fatal(err)
		}
		switch hdr.Typeflag {
		case tar.TypeReg:
			b, _ := io.ReadAll(tr)
			got[strings.TrimPrefix(hdr.Name, "./")] = string(b)
		case tar.TypeSymlink:
			got[hdr.Name] = "-> " + hdr.Linkname
		}
	}
}

func keys(m map[string]string) []string {
	var out []string
	for k := range m {
		out = append(out, k)
	}
	return out
}

// When root stops reading (the stream was refused), a backup process that
// goes on sending does not keep it waiting.
func TestTargetChildThatSendsForever(t *testing.T) {
	old := childArgs
	childArgs = []string{endlessChild}
	defer func() { childArgs = old }()
	done := make(chan error, 1)
	go func() {
		_, err := runTargetChildStream(context.Background(), targetRequest{Op: "restore"}, nil, func(r io.Reader) error {
			io.CopyN(io.Discard, r, 1<<20)
			return errors.New("refused")
		})
		done <- err
	}()
	select {
	case err := <-done:
		if err == nil || err.Error() != "refused" {
			t.Fatalf("err = %v", err)
		}
	case <-time.After(20 * time.Second):
		t.Fatal("still reading from the backup process")
	}
}

// When the run is stopped, a process the backup process left behind that
// holds its stdout does not keep root waiting.
func TestTargetChildWithProcessHoldingStdout(t *testing.T) {
	old := childArgs
	childArgs = []string{holdingChild}
	defer func() { childArgs = old }()
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() {
		_, err := runTargetChildStream(ctx, targetRequest{Op: "restore"}, nil, func(r io.Reader) error {
			_, err := io.Copy(io.Discard, r)
			return err
		})
		done <- err
	}()
	time.Sleep(500 * time.Millisecond)
	cancel()
	select {
	case err := <-done:
		if err == nil {
			t.Fatal("no error")
		}
	case <-time.After(15 * time.Second):
		t.Fatal("still reading from the backup process")
	}
}
