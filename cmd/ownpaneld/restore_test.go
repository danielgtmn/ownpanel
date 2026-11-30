package main

import (
	"context"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/danielgtmn/depot/local"
	"github.com/danielgtmn/ownpanel/internal/backup"
	backuprepo "github.com/danielgtmn/ownpanel/internal/backup/repo"
	"github.com/danielgtmn/ownpanel/internal/store"
	"github.com/danielgtmn/panzerschrank"
)

// A server backed up with backup-target comes back with restore, which
// reads the same settings; the download runs in the backup process and
// only the stream reaches the restore. The stored mail of a backup from a
// version with e-mail is left out.
func TestRestoreCommandLine(t *testing.T) {
	ctx := context.Background()
	data, mailDir, caddyDir, targetDir, etc := t.TempDir(), t.TempDir(), t.TempDir(), t.TempDir(), t.TempDir()
	writeFile(t, filepath.Join(data, "mail-tls", "cert.pem"), "MAIL CERT")
	st, err := store.Open(filepath.Join(data, backup.DBFile))
	if err != nil {
		t.Fatal(err)
	}
	st.Close()
	panelKey, err := panzerschrank.LoadOrCreateKey(filepath.Join(data, panzerschrank.KeyFile))
	if err != nil {
		t.Fatal(err)
	}
	writeFile(t, filepath.Join(data, "sites", "blog", "releases", "1", "index.html"), "<h1>blog</h1>")
	if err := os.Symlink("releases/1", filepath.Join(data, "sites", "blog", "current")); err != nil {
		t.Fatal(err)
	}
	writeFile(t, filepath.Join(caddyDir, "certificates", "a.crt"), "CADDY CERT")
	writeFile(t, filepath.Join(mailDir, "messages", "0123456789abcdef0123456789abcdef", "1.eml"), "Subject: hi\r\n\r\nbody\r\n")

	conf := filepath.Join(etc, "backup-target.json")
	if err := os.WriteFile(conf, []byte(`{"type": "local", "dir": "`+targetDir+`"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	keyFile := filepath.Join(etc, "backup-target.key")
	c := cli{t: t}
	common := []string{"-target", conf, "-key-file", keyFile, "-data", data}
	out, _ := c.must(append([]string{"backup-target", "init"}, common...)...)
	key := recoveryKeyPattern.FindString(out)
	if key == "" {
		t.Fatalf("no recovery key:\n%s", out)
	}
	c.must(append([]string{"backup-target", "run", "-caddy-storage", caddyDir, "-cache", ""}, common...)...)
	// The newest backup is one as a version with e-mail made it: with the
	// mail service's data and the mail host's certificates.
	rk, err := backuprepo.ParseRecoveryKey(key)
	if err != nil {
		t.Fatal(err)
	}
	ls, err := local.New(targetDir)
	if err != nil {
		t.Fatal(err)
	}
	r, err := backuprepo.Open(ctx, ls, rk, backuprepo.Options{})
	if err != nil {
		t.Fatal(err)
	}
	tree := func(root, name string) func(io.Writer) error {
		return func(w io.Writer) error { return backup.WriteTree(w, root, name) }
	}
	old, err := r.Backup(ctx, []backuprepo.Part{
		{Name: backup.DBFile, File: func(w io.Writer) error { return backup.WriteDB(w, data) }},
		{Name: panzerschrank.KeyFile, File: func(w io.Writer) error { _, err := w.Write(panelKey); return err }},
		{Name: "sites", Tar: tree(filepath.Join(data, "sites"), "sites")},
		{Name: backup.CaddyDir, Tar: tree(caddyDir, backup.CaddyDir)},
		{Name: backup.MailTLSDir, Tar: tree(filepath.Join(data, "mail-tls"), backup.MailTLSDir)},
		{Name: backup.MailDir, Tar: tree(mailDir, backup.MailDir)},
	}, backuprepo.BackupOptions{})
	if err != nil {
		t.Fatal(err)
	}
	ls.Close()

	// A new server: other directories, and the recovery key as typed in.
	base := t.TempDir()
	nd, nm, nc := filepath.Join(base, "data"), filepath.Join(base, "mail"), filepath.Join(base, "caddy", "storage")
	os.MkdirAll(filepath.Dir(nc), 0o755)
	keyIn := filepath.Join(etc, "typed-key")
	os.WriteFile(keyIn, []byte(strings.ToLower(key)+"\n"), 0o600)
	restore := func(extra ...string) (string, string, error) {
		args := append([]string{"restore", "-target", conf, "-recovery-key-file", keyIn,
			"-data", nd, "-mail-data", nm, "-caddy-storage", nc}, extra...)
		return c.run(args...)
	}

	list, errOut, err := restore("-list")
	if err != nil || !strings.Contains(list, "sites") || !strings.Contains(list, "mail") {
		t.Fatalf("list: %v\n%s\n%s", err, list, errOut)
	}
	// By its id: it may share its second with the backup before, and
	// "latest" could then pick either.
	_, errOut, err = restore("-snapshot", old.SnapshotID)
	if err != nil {
		t.Fatalf("restore: %v\n%s", err, errOut)
	}
	if !strings.Contains(errOut, mailLeftOut) || strings.Contains(errOut, "Not restored: mail") || !strings.Contains(errOut, "e-mail moved to OwnMail; the flag is ignored") {
		t.Errorf("the mail left out is not said:\n%s", errOut)
	}
	for p, want := range map[string]string{
		filepath.Join(nd, "secret.key"):                    string(panelKey),
		filepath.Join(nd, "sites/blog/current/index.html"): "<h1>blog</h1>",
		filepath.Join(nc, "certificates/a.crt"):            "CADDY CERT",
	} {
		b, err := os.ReadFile(p)
		if err != nil || string(b) != want {
			t.Errorf("%s: %q, %v", p, b, err)
		}
	}
	if b, _ := os.ReadFile(filepath.Join(nd, backup.DBFile)); !strings.HasPrefix(string(b), "SQLite format 3\x00") {
		t.Error("no database restored")
	}
	for _, p := range []string{nm, filepath.Join(nd, backup.MailTLSDir)} {
		if _, err := os.Lstat(p); !os.IsNotExist(err) {
			t.Errorf("mail restored to %s: %v", p, err)
		}
	}

	// The backup process's own error reaches the person restoring.
	if _, errOut, err := restore("-snapshot", "nope"); err == nil || strings.Contains(errOut, "frame") || !strings.Contains(errOut, "no such snapshot") {
		t.Errorf("unknown backup: %v\n%s", err, errOut)
	}

	// Again: everything is in the way now; nothing is overwritten.
	if _, errOut, err := restore("-snapshot", "latest"); err == nil || !strings.Contains(errOut, "-move-aside") {
		t.Fatalf("second restore: %v\n%s", err, errOut)
	}
	_, errOut, err = restore("-snapshot", "latest", "-move-aside", "-no-mail")
	if err != nil {
		t.Fatalf("restore -move-aside: %v\n%s", err, errOut)
	}
	if !strings.Contains(errOut, "Moved aside: "+filepath.Join(nd, "secret.key.before-restore-")) {
		t.Errorf("not moved aside:\n%s", errOut)
	}
	if strings.Contains(errOut, "Moved aside: "+nm) {
		t.Errorf("the mail was moved:\n%s", errOut)
	}

	// The same rules for the settings as the backup: a file others can
	// read is refused, and so is a plain folder.
	if _, errOut, err := c.run("restore", "-target", targetDir, "-list", "-recovery-key-file", keyIn); err == nil {
		t.Errorf("a folder as the target was accepted:\n%s", errOut)
	}
	os.Chmod(conf, 0o644)
	if _, errOut, err := restore("-list"); err == nil || !strings.Contains(errOut, "chmod 600") {
		t.Errorf("readable settings: %v\n%s", err, errOut)
	}
	os.Chmod(conf, 0o600)

	// A wrong key does not open the target.
	os.WriteFile(keyIn, []byte(strings.Replace(key, key[:1], map[bool]string{true: "B", false: "A"}[key[:1] == "A"], 1)+"\n"), 0o600)
	if _, errOut, err := restore("-list"); err == nil {
		t.Errorf("a wrong key was accepted:\n%s", errOut)
	}
}

// Ctrl-C while restore waits for the recovery key ends it.
func TestRestoreInterruptAtKey(t *testing.T) {
	etc := t.TempDir()
	conf := filepath.Join(etc, "backup-target.json")
	if err := os.WriteFile(conf, []byte(`{"type": "local", "dir": "`+t.TempDir()+`"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(os.Args[0], "restore", "-list", "-target", conf)
	cmd.Env = os.Environ()
	stdin, err := cmd.StdinPipe() // stays open: no key ever comes
	if err != nil {
		t.Fatal(err)
	}
	defer stdin.Close()
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() { done <- cmd.Wait() }()
	time.Sleep(time.Second)
	cmd.Process.Signal(os.Interrupt)
	select {
	case err := <-done:
		if err == nil {
			t.Fatal("restore succeeded")
		}
	case <-time.After(10 * time.Second):
		cmd.Process.Kill()
		t.Fatal("Ctrl-C at the recovery key did not end restore")
	}
}

// Names from the backup cannot steer the terminal.
func TestPrintChangedCleansNames(t *testing.T) {
	var b strings.Builder
	printChanged(&b, backup.TargetRestoreReport{Moved: []string{"/data/a\x1b[2Jb"}, Removed: []string{"/data/x\ry"}})
	if strings.ContainsAny(b.String(), "\x1b\r") {
		t.Errorf("%q", b.String())
	}
}
