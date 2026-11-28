package repo

import (
	"context"
	"io"
	"strings"
	"testing"
)

// The summary has the size of each part, in the order given; together
// they make the totals.
func TestBackupPartSummaries(t *testing.T) {
	ctx := context.Background()
	store, _ := newStore(t)
	r, _ := testRepo(t, store, Options{})
	parts := []Part{
		{Name: "ownpanel.db", File: func(w io.Writer) error { _, err := io.WriteString(w, strings.Repeat("d", 3000)); return err }},
		{Name: "sites", Tar: tarOf(file{name: "sites", dir: true}, file{name: "sites/a", body: "hello"}, file{name: "sites/b", body: strings.Repeat("b", 2000)})},
	}
	sum, err := r.Backup(ctx, parts, BackupOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if len(sum.Parts) != 2 || sum.Parts[0].Name != "ownpanel.db" || sum.Parts[1].Name != "sites" {
		t.Fatalf("%+v", sum.Parts)
	}
	db, sites := sum.Parts[0], sum.Parts[1]
	if db.Files != 1 || db.Bytes != 3000 || sites.Files != 2 || sites.Bytes != 2005 {
		t.Fatalf("%+v", sum.Parts)
	}
	if db.Files+sites.Files != sum.Files || db.Bytes+sites.Bytes != sum.Bytes || db.NewBytes+sites.NewBytes != sum.NewBytes || sites.NewBytes == 0 {
		t.Fatalf("parts %+v do not add up to %+v", sum.Parts, sum)
	}
	// Nothing new the second time.
	sum, err = r.Backup(ctx, parts, BackupOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if sum.Parts[1].Files != 2 || sum.Parts[1].NewBytes != 0 || sum.Parts[0].NewBytes != 0 {
		t.Fatalf("second run %+v", sum.Parts)
	}
}
