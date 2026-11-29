package main

import (
	"context"
	"io"
	"testing"

	"github.com/danielgtmn/depot/local"
	"github.com/danielgtmn/ownpanel/internal/apps/appdata"
	"github.com/danielgtmn/ownpanel/internal/backup"
	backuprepo "github.com/danielgtmn/ownpanel/internal/backup/repo"
	"github.com/danielgtmn/ownpanel/internal/backup/target"
)

// The backups of an app's data through the real child process: the list
// reads every backup, a restore's check only the one it names (#147
// re-check L-c).
func TestChildTargetsAppDataBackups(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	c := target.Config{Kind: target.Local, Dir: dir}
	key := backuprepo.NewRecoveryKey()
	s, _ := local.New(dir)
	if _, err := backuprepo.Init(ctx, s, key, backuprepo.Options{}); err != nil {
		t.Fatal(err)
	}
	src := &backup.AppDataSource{
		Apps: func(context.Context) ([]string, error) { return []string{"acme"}, nil },
		Write: func(_ context.Context, app string, w io.Writer) error {
			return appdata.Empty(w, app, "k1")
		},
	}
	var snaps []string
	for range 2 {
		resp, err := runTargetChild(ctx, targetRequest{Op: "run", Target: c, Key: key.Reveal(), Parts: []partSpec{{Name: backup.AppDataDir}}},
			[]sourcePart{appDataPart(ctx, src, nil)})
		if err != nil {
			t.Fatal(err)
		}
		snaps = append(snaps, resp.Backup.SnapshotID)
	}
	ct := childTargets{}
	all, err := ct.AppDataBackups(ctx, c, key.Reveal(), "acme", "")
	if err != nil || len(all.Backups) != 2 || all.Backups[0].Key != "k1" {
		t.Fatalf("all: %+v %v", all, err)
	}
	one, err := ct.AppDataBackups(ctx, c, key.Reveal(), "acme", snaps[0])
	if err != nil || len(one.Backups) != 1 || one.Backups[0].Snapshot != snaps[0] || one.Backups[0].SnapshotTime.IsZero() {
		t.Fatalf("one: %+v %v", one, err)
	}
	none, err := ct.AppDataBackups(ctx, c, key.Reveal(), "acme", "20990101T030000Z-0001")
	if err != nil || len(none.Backups) != 0 {
		t.Fatalf("a backup that is not there: %+v %v", none, err)
	}
	other, err := ct.AppDataBackups(ctx, c, key.Reveal(), "other", snaps[1])
	if err != nil || len(other.Backups) != 0 {
		t.Fatalf("another app: %+v %v", other, err)
	}
}
