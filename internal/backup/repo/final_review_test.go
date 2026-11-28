package repo

import (
	"archive/tar"
	"bytes"
	"errors"
	"io"
	"os"
	"testing"
)

// A skip report whose name lies outside its part fails the backup, like an
// entry with that name would.
func TestBadSkipReportFailsPart(t *testing.T) {
	store, _ := newStore(t)
	r, _ := testRepo(t, store, Options{})
	for _, bad := range []string{"../../etc/passwd", "mail/secret", "sites/../mail"} {
		var buf bytes.Buffer
		tw := tar.NewWriter(&buf)
		tw.WriteHeader(&tar.Header{Name: "sites/", Typeflag: tar.TypeDir, Mode: 0o755})
		tw.WriteHeader(&tar.Header{Name: bad, Typeflag: tar.TypeReg, Format: tar.FormatPAX,
			PAXRecords: map[string]string{PAXSkipped: "it could not be read"}})
		tw.Close()
		data := buf.Bytes()
		_, err := r.Backup(ctx, []Part{{Name: "sites", Tar: func(w io.Writer) error {
			_, err := w.Write(data)
			return err
		}}}, BackupOptions{})
		if err == nil {
			t.Errorf("report of %q accepted", bad)
		}
	}
}

// Open with an empty RecoveryKey fails like a wrong key instead of
// crashing.
func TestOpenWithEmptyKey(t *testing.T) {
	store, _ := newStore(t)
	testRepo(t, store, Options{})
	if _, err := Open(ctx, store, RecoveryKey{}, Options{}); !errors.Is(err, ErrWrongKey) {
		t.Fatalf("%v", err)
	}
}

// Strip naming an empty folder restores it (as empty) instead of saying
// nothing was selected.
func TestRestoreEmptyFolder(t *testing.T) {
	store, _ := newStore(t)
	r, _ := testRepo(t, store, Options{})
	var buf bytes.Buffer
	tw := tar.NewWriter(&buf)
	tw.WriteHeader(&tar.Header{Name: "sites/", Typeflag: tar.TypeDir, Mode: 0o755})
	tw.WriteHeader(&tar.Header{Name: "sites/empty/", Typeflag: tar.TypeDir, Mode: 0o755})
	tw.Close()
	data := buf.Bytes()
	sum := mustBackup(t, r, Part{Name: "sites", Tar: func(w io.Writer) error {
		_, err := w.Write(data)
		return err
	}})
	if _, err := r.RestoreTar(ctx, sum.SnapshotID, io.Discard, RestoreOptions{Strip: "sites/empty"}); err != nil {
		t.Fatalf("tar: %v", err)
	}
	root, _ := os.OpenRoot(t.TempDir())
	defer root.Close()
	if _, err := r.RestoreFiles(ctx, sum.SnapshotID, root, RestoreOptions{Strip: "sites/empty"}); err != nil {
		t.Fatalf("files: %v", err)
	}
}
