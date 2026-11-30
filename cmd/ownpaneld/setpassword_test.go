package main

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"github.com/danielgtmn/ownpanel/internal/backup"
	"github.com/danielgtmn/ownpanel/internal/caddy"
	"github.com/danielgtmn/ownpanel/internal/panel"
	"github.com/danielgtmn/ownpanel/internal/store"
)

// openPanel opens the panel on dir like set-password does.
func openPanel(t *testing.T, dir string) (*panel.Service, func()) {
	t.Helper()
	st, err := store.Open(filepath.Join(dir, backup.DBFile))
	if err != nil {
		t.Fatal(err)
	}
	svc, err := panel.New(panel.Config{Store: st, Web: noWeb{},
		Caddy: caddy.Options{AdminListen: "127.0.0.1:2019", StorageDir: filepath.Join(dir, "caddy"), TLSMode: caddy.TLSOff, HTTPPort: 80, HTTPSPort: 443}})
	if err != nil {
		t.Fatal(err)
	}
	return svc, func() { st.Close() }
}

func signsIn(t *testing.T, dir, name, password string) bool {
	t.Helper()
	svc, done := openPanel(t, dir)
	defer done()
	_, _, err := svc.Login(context.Background(), panel.Credentials{Name: name, Password: password, ClientIP: "192.0.2.7"})
	return err == nil
}

func TestSetPasswordCommand(t *testing.T) {
	dir := t.TempDir()
	svc, done := openPanel(t, dir)
	if _, err := svc.CreateUser(context.Background(), panel.System, panel.NewUser{Name: "root", Password: "old-password-1", Role: store.RoleAdmin}); err != nil {
		t.Fatal(err)
	}
	done()

	// A printed random password.
	out, err := exec.Command(os.Args[0], "set-password", "-data", dir, "-user", "root").CombinedOutput()
	if err != nil {
		t.Fatalf("%v: %s", err, out)
	}
	m := regexp.MustCompile(`New password for root: (\S+)`).FindStringSubmatch(string(out))
	if m == nil || len(m[1]) != generatedPasswordLen {
		t.Fatalf("no new password printed: %s", out)
	}
	if signsIn(t, dir, "root", "old-password-1") || !signsIn(t, dir, "root", m[1]) {
		t.Fatal("the printed password does not sign in, or the old one still does")
	}

	// One from standard input, never printed.
	cmd := exec.Command(os.Args[0], "set-password", "-data", dir, "-user", "root", "-password-stdin")
	cmd.Stdin = strings.NewReader("given-password-1\n")
	out, err = cmd.CombinedOutput()
	if err != nil || strings.Contains(string(out), "given-password-1") || !strings.Contains(string(out), "sessions of root were ended") {
		t.Fatalf("%v: %s", err, out)
	}
	if !signsIn(t, dir, "root", "given-password-1") {
		t.Fatal("the given password does not sign in")
	}

	// A relative data directory works too.
	cmd = exec.Command(os.Args[0], "set-password", "-data", filepath.Base(dir), "-user", "root", "-password-stdin")
	cmd.Dir = filepath.Dir(dir)
	cmd.Stdin = strings.NewReader("relative-password-1\n")
	if out, err := cmd.CombinedOutput(); err != nil || !signsIn(t, dir, "root", "relative-password-1") {
		t.Fatalf("relative -data: %v: %s", err, out)
	}

	// Refused: an unknown person, a short password, no database.
	for _, c := range []struct {
		args  []string
		stdin string
		want  string
	}{
		{[]string{"-data", dir, "-user", "nobody"}, "", "not found"},
		{[]string{"-data", dir, "-user", "root", "-password-stdin"}, "short\n", "between"},
		{[]string{"-data", t.TempDir(), "-user", "root"}, "", "no panel database"},
	} {
		cmd := exec.Command(os.Args[0], append([]string{"set-password"}, c.args...)...)
		cmd.Stdin = strings.NewReader(c.stdin)
		out, err := cmd.CombinedOutput()
		if err == nil || !strings.Contains(string(out), c.want) {
			t.Errorf("%v: %v %s", c.args, err, out)
		}
	}
}
