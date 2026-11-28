package target

import (
	"archive/tar"
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"io"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/danielgtmn/depot"
	"github.com/danielgtmn/ownpanel/internal/backup/repo"
)

// roundTrip sets up a backup target with cfg, backs up twice, lists,
// checks, restores and removes everything it wrote.
func roundTrip(t *testing.T, cfg Config) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
	defer cancel()
	store, err := cfg.Open(ctx)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { store.Close() })
	t.Cleanup(func() { // runs first

		var names []string
		store.List(context.Background(), "", func(i depot.Info) error { names = append(names, i.Name); return nil })
		for _, n := range names {
			store.Delete(context.Background(), n)
		}
	})

	key := repo.NewRecoveryKey()
	r, err := repo.Init(ctx, store, key, repo.Options{Host: "test"})
	if err != nil {
		t.Fatal(err)
	}
	content := bytes.Repeat([]byte("ownpanel "), 300_000) // > 2 MiB
	part := []repo.Part{{Name: "sites", Tar: func(w io.Writer) error {
		tw := tar.NewWriter(w)
		tw.WriteHeader(&tar.Header{Name: "sites/", Typeflag: tar.TypeDir, Mode: 0o755})
		tw.WriteHeader(&tar.Header{Name: "sites/a.txt", Typeflag: tar.TypeReg, Mode: 0o644, Size: int64(len(content))})
		tw.Write(content)
		return tw.Close()
	}}}
	first, err := r.Backup(ctx, part, repo.BackupOptions{})
	if err != nil {
		t.Fatal(err)
	}
	second, err := r.Backup(ctx, part, repo.BackupOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if first.NewObjects == 0 || second.NewObjects != 0 {
		t.Fatalf("new objects: first %d, second %d", first.NewObjects, second.NewObjects)
	}

	r2, err := repo.Open(ctx, store, key, repo.Options{Host: "test"})
	if err != nil {
		t.Fatal(err)
	}
	snaps, err := r2.Snapshots(ctx)
	if err != nil || len(snaps) != 2 {
		t.Fatalf("snapshots: %v %v", snaps, err)
	}
	if _, err := r2.Check(ctx, repo.CheckOptions{ReadData: true}); err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	if _, err := r2.RestoreTar(ctx, second.SnapshotID, &out, repo.RestoreOptions{}); err != nil {
		t.Fatal(err)
	}
	if !bytes.Contains(out.Bytes(), content[:1000]) {
		t.Fatal("restored archive lacks the content")
	}
	if _, err := repo.Open(ctx, store, repo.NewRecoveryKey(), repo.Options{}); err != repo.ErrWrongKey {
		t.Fatalf("wrong key: %v", err)
	}
}

func randomName() string {
	b := make([]byte, 6)
	rand.Read(b)
	return "ownpanel-test-" + hex.EncodeToString(b)
}

func hostKeys(s string) []string {
	var keys []string
	for _, line := range strings.Split(s, "\n") {
		if line = strings.TrimSpace(line); line != "" && !strings.HasPrefix(line, "#") {
			keys = append(keys, line)
		}
	}
	return keys
}

// The test servers of depot (scripts/test-services.sh there): MinIO and
// an SFTP server in a container. Skipped unless their variables are set.

func TestServiceS3(t *testing.T) {
	endpoint := os.Getenv("DEPOT_TEST_S3_ENDPOINT")
	if endpoint == "" {
		t.Skip("DEPOT_TEST_S3_ENDPOINT not set (see depot's scripts/test-services.sh)")
	}
	roundTrip(t, Config{
		Kind: S3, Endpoint: endpoint, Region: os.Getenv("DEPOT_TEST_S3_REGION"),
		Bucket: os.Getenv("DEPOT_TEST_S3_BUCKET"), Prefix: randomName(), PathStyle: os.Getenv("DEPOT_TEST_S3_VIRTUAL_HOSTED") == "",
		AccessKeyID: os.Getenv("DEPOT_TEST_S3_ACCESS_KEY"), SecretAccessKey: os.Getenv("DEPOT_TEST_S3_SECRET_KEY"),
	})
}

func TestServiceSFTP(t *testing.T) {
	addr := os.Getenv("DEPOT_TEST_SFTP_ADDR")
	if addr == "" {
		t.Skip("DEPOT_TEST_SFTP_ADDR not set (see depot's scripts/test-services.sh)")
	}
	key, err := os.ReadFile(os.Getenv("DEPOT_TEST_SFTP_KEY"))
	if err != nil {
		t.Fatal(err)
	}
	cfg := Config{
		Kind: SFTP, Address: addr, User: os.Getenv("DEPOT_TEST_SFTP_USER"), PrivateKey: string(key),
		HostKeys: hostKeys(os.Getenv("DEPOT_TEST_SFTP_HOSTKEY")), Root: os.Getenv("DEPOT_TEST_SFTP_ROOT"),
	}
	roundTrip(t, cfg)

	// A wrong host key is refused before anything is sent.
	cfg.HostKeys = []string{"ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAIJdD7y3aLq454yWBdwLWbieU1ebz9/cu7/QEXn9OIeZJ"}
	if s, err := cfg.Open(context.Background()); err == nil {
		s.Close()
		t.Fatal("a wrong host key was accepted")
	}
}
