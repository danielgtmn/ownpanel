package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/danielgtmn/ownpanel/internal/store"
)

func TestParseDataQuotas(t *testing.T) {
	got, err := parseDataQuotas([]byte("0 16777216\n2 33554432\n"), 3, 64<<20)
	if err != nil || got[0] != 16<<20 || got[2] != 32<<20 || len(got) != 2 {
		t.Fatalf("%v %v", got, err)
	}
	if got, err := parseDataQuotas(nil, 3, 64<<20); err != nil || len(got) != 0 {
		t.Fatalf("empty: %v %v", got, err)
	}
	for _, bad := range []string{
		"3 16777216\n",                      // slot beyond the apps
		"-1 16777216\n",                     // negative
		"0 1024\n",                          // below the least
		"0 33554432\n1 33554432\n",          // more than the room together
		"0 16777216\n0 16777216\n",          // twice
		"0 16777216 1\n",                    // extra field
		"0 16777216; touch /x\n",            // not a number
		"0 99999999999999999999999999999\n", // overflow
	} {
		if _, err := parseDataQuotas([]byte(bad), 3, 48<<20); err == nil {
			t.Errorf("%q accepted", bad)
		}
	}
}

// The limits file is read without following a link.
func TestReadAppsQuotaFile(t *testing.T) {
	work := t.TempDir()
	os.Mkdir(filepath.Join(work, "state"), 0o700)
	if data, err := readAppsQuotaFile(work); err != nil || data != nil {
		t.Fatalf("missing: %q %v", data, err)
	}
	f := filepath.Join(work, "state", "data-quotas")
	os.WriteFile(f, []byte("0 16777216\n"), 0o600)
	if data, err := readAppsQuotaFile(work); err != nil || string(data) != "0 16777216\n" {
		t.Fatalf("%q %v", data, err)
	}
	other := filepath.Join(t.TempDir(), "secret")
	os.WriteFile(other, []byte("0 1\n"), 0o600)
	os.Remove(f)
	os.Symlink(other, f)
	if _, err := readAppsQuotaFile(work); err == nil {
		t.Error("a link was followed")
	}
	os.Remove(f)
	os.WriteFile(f, make([]byte, 70<<10), 0o600)
	if _, err := readAppsQuotaFile(work); err == nil {
		t.Error("a large file was read")
	}
	os.Remove(f)
	os.RemoveAll(filepath.Join(work, "state"))
	os.Symlink(t.TempDir(), filepath.Join(work, "state"))
	if _, err := readAppsQuotaFile(work); err == nil {
		t.Error("a linked folder was followed")
	}
}

func TestAppsReady(t *testing.T) {
	dir := t.TempDir()
	for content, want := range map[string]bool{
		"# Written by install.sh: whether running apps was set up on this server.\nstate=ready\nreason=\ndetail=\n": true,
		"# Written by install.sh\nstate=unavailable\nreason=disk\n":                                                 false,
		"state=off\n": false,
	} {
		f := filepath.Join(dir, "apps")
		os.WriteFile(f, []byte(content), 0o644)
		if got := appsReady(f); got != want {
			t.Errorf("%q: %v", content, got)
		}
	}
}

// With apps set up but the app service not running, ownpaneld backup still
// writes the archive (without the apps' data), says so and ends with an
// error (#147 review L4).
func TestBackupWithoutAppService(t *testing.T) {
	data := t.TempDir()
	st, err := store.Open(filepath.Join(data, "ownpanel.db"))
	if err != nil {
		t.Fatal(err)
	}
	st.Close()
	state := filepath.Join(t.TempDir(), "apps")
	os.WriteFile(state, []byte("# Written by install.sh\nstate=ready\n"), 0o644)
	old := appsStateFile
	appsStateFile = state
	t.Cleanup(func() { appsStateFile = old })
	out := filepath.Join(t.TempDir(), "b.tar.gz")
	err = runBackup([]string{"-data", data, "-out", out, "-caddy-storage", filepath.Join(data, "none"), "-mail-data", filepath.Join(data, "none"),
		"-app-service", filepath.Join(t.TempDir(), "missing.sock")})
	if err == nil || !strings.Contains(err.Error(), "written, but without") {
		t.Fatalf("err %v", err)
	}
	if fi, serr := os.Stat(out); serr != nil || fi.Size() == 0 {
		t.Fatalf("no archive: %v", serr)
	}
	// With -no-app-data it is a backup like any other.
	out2 := filepath.Join(t.TempDir(), "b.tar.gz")
	if err := runBackup([]string{"-data", data, "-out", out2, "-caddy-storage", filepath.Join(data, "none"), "-mail-data", filepath.Join(data, "none"), "-no-app-data"}); err != nil {
		t.Fatal(err)
	}
}

func TestKeyWarning(t *testing.T) {
	for _, c := range []struct {
		from, to, archive, app string
		warn                   bool
	}{
		{"shop", "shop", "k1", "k1", false},
		{"shop", "shop", "k1", "k2", true},
		{"shop", "shop", "", "k2", false},
		{"shop", "shop", "k1", "", false},
		{"old", "shop", "k1", "k2", false},
	} {
		if got := keyWarning(c.from, c.to, c.archive, c.app) != ""; got != c.warn {
			t.Errorf("%+v: warned %v", c, got)
		}
	}
}
