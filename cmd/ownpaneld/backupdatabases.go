package main

import (
	"archive/tar"
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"strings"
	"time"

	"github.com/danielgtmn/ownpanel/internal/apps"
	"github.com/danielgtmn/ownpanel/internal/backup"
	backuprepo "github.com/danielgtmn/ownpanel/internal/backup/repo"
	"github.com/danielgtmn/ownpanel/internal/backup/target"
	"github.com/danielgtmn/ownpanel/internal/backup/worker"
	"github.com/danielgtmn/ownpanel/internal/panel"
)

// Databases in backups (#241): their dumps, written by the app service
// (the engine's fixed dump command in the running database), kept as the
// part backup.DatabasesDir next to the data of the apps, with the sites.
// A whole-server restore leaves it out (the databases need the app service
// first); one database's dump is restored from the panel.

// databaseSource returns where the backup gets the dumps of the databases:
// the app service at socket; nil when apps are not set up here.
func databaseSource(socket string) (*backup.DatabaseSource, error) {
	if _, err := os.Stat(appsStateFile); errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	fi, err := os.Stat(socket)
	if err != nil || fi.Mode()&fs.ModeSocket == 0 {
		if !appsReady(appsStateFile) {
			return nil, nil
		}
		return nil, fmt.Errorf("the app service does not run (%s), so the databases cannot be backed up; start it (systemctl start ownpanel-apps)", socket)
	}
	c := apps.NewClient(socket)
	return &backup.DatabaseSource{
		List: func(ctx context.Context) ([]backup.DatabaseInfo, error) {
			list, err := c.DataList(ctx)
			if err != nil {
				return nil, err
			}
			var out []backup.DatabaseInfo
			for _, d := range list {
				if d.Engine != "" {
					out = append(out, backup.DatabaseInfo{Name: d.App, Engine: d.Engine, Key: d.Key})
				}
			}
			return out, nil
		},
		Dump: func(ctx context.Context, name string) (io.ReadCloser, error) {
			ctx, cancel := context.WithTimeout(ctx, apps.DataStreamTimeout)
			rc, err := c.Dump(ctx, name)
			if err != nil {
				cancel()
				return nil, err
			}
			return cancelCloser{rc, cancel}, nil
		},
	}, nil
}

type cancelCloser struct {
	io.ReadCloser
	cancel context.CancelFunc
}

func (c cancelCloser) Close() error {
	err := c.ReadCloser.Close()
	c.cancel()
	return err
}

// databasesPart is the part backup.DatabasesDir of a backup to a target.
func databasesPart(ctx context.Context, src *backup.DatabaseSource) sourcePart {
	return sourcePart{name: backup.DatabasesDir, write: func(w io.Writer) error {
		tw := tar.NewWriter(w)
		st, err := backup.WriteDatabases(ctx, tw, *src, nil)
		if err != nil {
			return err
		}
		reportDatabases(st)
		return tw.Close()
	}}
}

func reportDatabases(st backup.DatabaseStats) {
	if len(st.Failed) > 0 {
		fmt.Fprintf(os.Stderr, "Warning: %d databases could not be backed up (%s): %v\n", len(st.Failed), strings.Join(st.Failed, ", "), st.FailedErr)
	}
}

// ---- backup targets: the panel lists and restores one database ----

// databaseRow is one backup that holds a complete dump of a database.
type databaseRow struct {
	Snapshot     string    `json:"snapshot"`
	SnapshotTime time.Time `json:"snapshot_time"`
	Bytes        int64     `json:"bytes"`
	Engine       string    `json:"engine"`
	Key          string    `json:"key"`
}

// databaseBackups lists the backups that hold a complete dump of the
// database name; with only set, just that backup is read.
func databaseBackups(ctx context.Context, r *backuprepo.Repo, name, only string) ([]databaseRow, int, error) {
	rows := []databaseRow{}
	if !apps.ValidApp(name) {
		return rows, 0, errors.New("not a valid database")
	}
	var ids []string
	if only != "" {
		ids = []string{only}
	} else {
		infos, err := r.Snapshots(ctx)
		if err != nil {
			return rows, 0, err
		}
		for _, info := range infos {
			ids = append(ids, info.ID)
		}
	}
	unread := 0
	for _, id := range ids {
		s, err := r.Snapshot(ctx, id)
		if only != "" && errors.Is(err, backuprepo.ErrSnapshotNotFound) {
			return rows, 0, nil
		}
		if err != nil {
			if ctx.Err() != nil {
				return rows, unread, ctx.Err()
			}
			unread++
			continue
		}
		sc := backup.DatabaseScanner{Name: name}
		failed := false
		for e, err := range s.Entries(ctx) {
			if err != nil {
				if ctx.Err() != nil {
					return rows, unread, ctx.Err()
				}
				unread++
				failed = true
				break
			}
			sc.Entry(e.Path, e.Size, e.Mode.IsRegular())
		}
		if failed {
			continue
		}
		if d := sc.Result(); d.Complete {
			rows = append(rows, databaseRow{Snapshot: id, SnapshotTime: s.Time, Bytes: d.Bytes, Engine: d.Engine, Key: d.Key})
		}
	}
	return rows, unread, nil
}

// restoreDatabase writes the entries of a database in a backup to
// restoreFD as a tar stream (backup.ReadDump reads the dump from it).
func restoreDatabase(ctx context.Context, r *backuprepo.Repo, req targetRequest) error {
	if !apps.ValidApp(req.Site) {
		return errors.New("not a valid database")
	}
	out := os.NewFile(restoreFD, "restore")
	if out == nil {
		return errors.New("no place to write the restored dump to")
	}
	defer out.Close()
	if fi, err := out.Stat(); err != nil || fi.Mode()&fs.ModeNamedPipe == 0 {
		return errors.New("no place to write the restored dump to")
	}
	top := backup.DatabasesDir + "/" + req.Site
	_, err := r.RestoreTar(ctx, req.Snapshot, out, backuprepo.RestoreOptions{Filter: func(p string) bool {
		return p == top || strings.HasPrefix(p, top+"/")
	}})
	if errors.Is(err, backuprepo.ErrNothingSelected) {
		return &worker.TargetError{Code: worker.CodeNotFound, Msg: "the dump of this database is not in the backup"}
	}
	if err != nil {
		return err
	}
	return out.Close()
}

// childTargets' side (panel.BackupDatabases).
var _ panel.BackupDatabases = childTargets{}

func (childTargets) DatabaseBackups(ctx context.Context, c target.Config, key, name, backupID string) (panel.BackupDatabaseScan, error) {
	resp, err := runTargetChild(ctx, targetRequest{Op: "database-backups", Target: c, Key: key, Site: name, Snapshot: backupID}, nil)
	if err != nil {
		return panel.BackupDatabaseScan{}, err
	}
	out := panel.BackupDatabaseScan{Unread: max(resp.SiteVersionsUnread, 0)}
	for _, row := range resp.Databases {
		out.Backups = append(out.Backups, panel.BackupDatabaseRow{Snapshot: clean(row.Snapshot), SnapshotTime: row.SnapshotTime,
			Bytes: row.Bytes, Engine: clean(row.Engine), Key: row.Key})
	}
	return out, nil
}

func (childTargets) RestoreDatabase(ctx context.Context, c target.Config, key, snapshot, name string, w io.Writer) error {
	_, err := runTargetChildOut(ctx, targetRequest{Op: "restore-database", Target: c, Key: key, Snapshot: snapshot, Site: name}, nil, w)
	if err != nil {
		return fmt.Errorf("restore the dump: %w", err)
	}
	return nil
}
