package panel

import (
	"archive/tar"
	"context"
	"errors"
	"io"
	"log/slog"
	"slices"
	"time"

	"github.com/danielgtmn/ownpanel/internal/apps"
	"github.com/danielgtmn/ownpanel/internal/backup"
	"github.com/danielgtmn/ownpanel/internal/backup/target"
	"github.com/danielgtmn/ownpanel/internal/backup/worker"
	"github.com/danielgtmn/ownpanel/internal/store"
)

// Databases in backups (#241): every backup of the sites holds the dump of
// every database (backup.DatabasesDir). Whoever may change a database
// restores it from a backup made since it was created: the apps linked to
// it stop, the dump is read into it, and they start again.

// BackupDatabases is what the panel needs of the backup targets for
// databases (cmd/ownpaneld's childTargets).
type BackupDatabases interface {
	// DatabaseBackups lists the backups that hold a complete dump of the
	// database name; with backup set, only that one is read.
	DatabaseBackups(ctx context.Context, t target.Config, key, name, backup string) (BackupDatabaseScan, error)
	// RestoreDatabase writes the entries of the database in a backup to w
	// as a tar stream (backup.ReadDump reads it). Untrusted.
	RestoreDatabase(ctx context.Context, t target.Config, key, backup, name string, w io.Writer) error
}

// BackupDatabaseScan is what DatabaseBackups found on one target.
type BackupDatabaseScan struct {
	Backups []BackupDatabaseRow
	Unread  int
}

// BackupDatabaseRow is one backup with a complete dump of a database.
type BackupDatabaseRow struct {
	Snapshot     string
	SnapshotTime time.Time
	Bytes        int64
	Engine       string
	// Key is the key of the database's data the dump names.
	Key string
}

// DatabaseBackup is a backup that holds a database's dump.
type DatabaseBackup struct {
	Target     string    `json:"target"`
	TargetName string    `json:"target_name"`
	Backup     string    `json:"backup"`
	BackupTime time.Time `json:"backup_time"`
	Bytes      int64     `json:"bytes"`
}

// DatabaseBackups is what DatabaseBackupList found, newest first.
type DatabaseBackups struct {
	Backups  []DatabaseBackup    `json:"backups"`
	Problems []SiteBackupProblem `json:"problems"`
}

// RestoreDatabaseInput chooses the backup to restore a database from.
type RestoreDatabaseInput struct {
	Target string `json:"target"`
	Backup string `json:"backup"`
}

// dumpOfDatabase: a dump in a backup belongs to the database: it names
// the key of its data (new for every database, also one with the name of
// a deleted one) and its engine, and the backup is not older than it.
func dumpOfDatabase(b BackupDatabaseRow, d store.Database) bool {
	return backupSnapshotRe.MatchString(b.Snapshot) && b.Bytes >= 0 && b.Key == d.ID && b.Engine == d.Engine &&
		!b.SnapshotTime.Before(d.CreatedAt)
}

func (s *Service) databaseBackupTargets(ctx context.Context, a Actor, name string) (store.Database, BackupDatabases, error) {
	d, err := s.changeableDatabase(ctx, a, name)
	if err != nil {
		return store.Database{}, nil, err
	}
	if !a.canChangeDatabase(d) {
		return store.Database{}, nil, errorf(Forbidden, "this access token cannot change this database")
	}
	b, _ := s.backups.cfg.Targets.(BackupDatabases)
	return d, b, nil
}

// DatabaseBackupList lists the backups of every target that hold a dump of
// the database made since it was created.
func (s *Service) DatabaseBackupList(ctx context.Context, a Actor, name string) (DatabaseBackups, error) {
	out := DatabaseBackups{Backups: []DatabaseBackup{}, Problems: []SiteBackupProblem{}}
	d, targets, err := s.databaseBackupTargets(ctx, a, name)
	if err != nil {
		return out, err
	}
	if targets == nil || s.secrets == nil {
		return out, nil
	}
	list, err := s.store.BackupTargets(ctx)
	if err != nil || len(list) == 0 {
		return out, storeError(err)
	}
	k, _, err := s.backupRecoveryKey(ctx, false)
	if err != nil {
		return out, newError(Internal, err)
	}
	key := k.Reveal()
	if !s.siteJobs.start("scan database " + d.Name) {
		return out, errorf(Conflict, "the backups of this database are being looked through already; try again when that is done")
	}
	defer s.siteJobs.done("scan database " + d.Name)
	for _, t := range list {
		c, err := s.backupConfig(t)
		if err != nil {
			out.Problems = append(out.Problems, SiteBackupProblem{Target: t.ID, TargetName: t.Name, Error: "the settings of this target could not be read"})
			continue
		}
		lctx, cancel := context.WithTimeout(ctx, backupListTimeout)
		scan, err := targets.DatabaseBackups(lctx, c, key, d.Name, "")
		cancel()
		if err != nil {
			if ctx.Err() != nil {
				return out, ctx.Err()
			}
			out.Problems = append(out.Problems, SiteBackupProblem{Target: t.ID, TargetName: t.Name, Error: backupFailure(err, c, key).Msg})
			continue
		}
		switch {
		case len(scan.Backups) == 0 && !worker.HasPart(targetParts(t), worker.PartSites):
			out.Problems = append(out.Problems, SiteBackupProblem{Target: t.ID, TargetName: t.Name, Error: "this target does not back up sites and databases"})
		case scan.Unread > 0:
			out.Problems = append(out.Problems, SiteBackupProblem{Target: t.ID, TargetName: t.Name,
				Error: "some backups on this target could not be read through, so backups of the database may be missing"})
		}
		for _, b := range scan.Backups {
			if dumpOfDatabase(b, d) {
				out.Backups = append(out.Backups, DatabaseBackup{Target: t.ID, TargetName: t.Name, Backup: b.Snapshot, BackupTime: b.SnapshotTime, Bytes: b.Bytes})
			}
		}
	}
	slices.SortFunc(out.Backups, func(x, y DatabaseBackup) int { return y.BackupTime.Compare(x.BackupTime) })
	return out, nil
}

// RestoreDatabase replaces the content of a database with its dump in a
// backup. The apps linked to it stop while that runs and start again
// afterwards, also when it failed.
func (s *Service) RestoreDatabase(ctx context.Context, a Actor, name string, in RestoreDatabaseInput) (Database, error) {
	d, targets, err := s.databaseBackupTargets(ctx, a, name)
	if err != nil {
		return Database{}, err
	}
	if !backupSnapshotRe.MatchString(in.Backup) {
		return Database{}, errorf(Invalid, "choose the backup to restore the database from")
	}
	if targets == nil || s.secrets == nil {
		return Database{}, errorf(NotFound, "backup target not found")
	}
	dr := s.databaseRunner()
	if dr == nil || d.State != store.DatabaseReady {
		return Database{}, errorf(Conflict, "the database does not run, so nothing can be restored into it")
	}
	t, err := s.store.BackupTarget(ctx, in.Target)
	if err != nil {
		if e := storeError(err); KindOf(e) == NotFound {
			return Database{}, errorf(NotFound, "backup target not found")
		}
		return Database{}, storeError(err)
	}
	c, err := s.backupConfig(t)
	if err != nil {
		return Database{}, newError(Internal, err)
	}
	k, _, err := s.backupRecoveryKey(ctx, false)
	if err != nil {
		return Database{}, newError(Internal, err)
	}
	key := k.Reveal()
	// The backup must hold a complete dump of this database, by the
	// target's own word: the dump is read into the database as it comes,
	// and its end says whether it is whole.
	lctx, lcancel := context.WithTimeout(ctx, backupListTimeout)
	scan, err := targets.DatabaseBackups(lctx, c, key, d.Name, in.Backup)
	lcancel()
	if err != nil {
		if ctx.Err() != nil {
			return Database{}, ctx.Err()
		}
		return Database{}, backupFailure(err, c, key)
	}
	if !slices.ContainsFunc(scan.Backups, func(b BackupDatabaseRow) bool { return b.Snapshot == in.Backup && dumpOfDatabase(b, d) }) {
		return Database{}, errorf(NotFound, "this database is not in that backup")
	}
	if !s.siteJobs.start(databaseRestoreJob(d.Name)) {
		return Database{}, errorf(Conflict, "this database is being restored already; try again when that is done")
	}
	defer s.siteJobs.done(databaseRestoreJob(d.Name))
	ctx = context.WithoutCancel(ctx)
	// A password reset refuses to start from now on; one in flight ends
	// under the database's lock first, and the database is read again.
	unlock := s.appLock(d.Name)
	d, err = s.sameDatabase(ctx, d)
	unlock()
	if err != nil {
		return Database{}, err
	}
	if d.State != store.DatabaseReady {
		return Database{}, errorf(Conflict, "the database does not run, so nothing can be restored into it")
	}

	stopped := s.stopLinkedApps(ctx, a, d.Name)
	defer s.startLinkedApps(ctx, a, stopped)

	rctx, cancel := context.WithTimeout(ctx, apps.DataStreamTimeout)
	defer cancel()
	// target → check → app service, through two pipes.
	fromTarget, toCheck := io.Pipe()
	fromCheck, toService := io.Pipe()
	var childErr, checkErr error
	done := make(chan struct{}, 2)
	go func() {
		childErr = targets.RestoreDatabase(rctx, c, key, in.Backup, d.Name, toCheck)
		toCheck.CloseWithError(childErr)
		done <- struct{}{}
	}()
	go func() {
		_, checkErr = backup.ReadDump(tar.NewReader(fromTarget), d.Name, toService)
		fromTarget.CloseWithError(errors.New("checked"))
		toService.CloseWithError(checkErr)
		done <- struct{}{}
	}()
	rerr := dr.Restore(rctx, d.Name, fromCheck)
	fromCheck.CloseWithError(errors.New("stopped"))
	cancel()
	<-done
	<-done
	// Whatever was read of the dump, also of one that failed halfway, the
	// current password is set again (dumps are made without passwords, but
	// one may still carry the password of its time), so the linked apps and
	// later dumps can log in.
	pwProblem := s.setRestoredPassword(ctx, dr, d)
	var serviceAnswer *apps.Error
	switch {
	case rerr == nil && checkErr == nil:
	case errors.As(rerr, &serviceAnswer):
		s.record(ctx, a, "database.restore-failed", d.Name, t.Name)
		return Database{}, withNote(appError(rerr), pwProblem)
	case childErr != nil && worker.CodeOf(childErr) == worker.CodeNotFound:
		return Database{}, withNote(errorf(NotFound, "this database is not in that backup"), pwProblem)
	case childErr != nil:
		s.record(ctx, a, "database.restore-failed", d.Name, t.Name)
		return Database{}, withNote(backupFailure(childErr, c, key), pwProblem)
	case checkErr != nil:
		s.record(ctx, a, "database.restore-failed", d.Name, t.Name)
		slog.Warn("a database's dump in a backup cannot be restored", "database", d.Name, "err", checkErr)
		return Database{}, withNote(errorf(Invalid, "the dump in that backup cannot be restored: %s; what was read of it may be in the database now", cleanDetail(checkErr.Error())), pwProblem)
	default:
		s.record(ctx, a, "database.restore-failed", d.Name, t.Name)
		return Database{}, withNote(appError(rerr), pwProblem)
	}
	slog.Info("restored a database from a backup", "database", d.Name, "backup", in.Backup)
	s.record(ctx, a, "database.restored", d.Name, in.Backup+" ("+t.Name+")")
	view, err := s.Database(ctx, a, d.Name)
	if err != nil {
		return Database{}, err
	}
	if pwProblem != "" {
		view.Problems = append(view.Problems, pwProblem)
	}
	return view, nil
}

// databaseRestoreJob is the siteJobs key of a restore of a database.
func databaseRestoreJob(name string) string { return "restore database " + name }

// errRestoredPassword is what a person is told when the password of a
// restored database could not be set again.
const errRestoredPassword = "the database's password could not be set again after the restore, so the linked apps may not be able to connect; reset the password"

// setRestoredPassword sets the stored password of d inside the database
// after a restore; it says what went wrong ("" when nothing did).
func (s *Service) setRestoredPassword(ctx context.Context, dr DatabaseRunner, d store.Database) string {
	unlock := s.appLock(d.Name)
	defer unlock()
	cur, err := s.sameDatabase(ctx, d)
	if err != nil {
		return ""
	}
	pw, err := s.openDatabasePassword(cur.Password)
	if err != nil {
		return errRestoredPassword
	}
	if err := dr.SetDatabasePassword(ctx, d.Name, pw); err != nil {
		slog.Error("setting the password of a restored database again", "database", d.Name, "err", err)
		return errRestoredPassword
	}
	return ""
}

// withNote adds note to the message of err, keeping its kind.
func withNote(err error, note string) error {
	if note == "" || err == nil {
		return err
	}
	return errorf(KindOf(err), "%s; %s", errorMessage(err), note)
}

// stoppedApp is a live app version stopped for a restore.
type stoppedApp struct{ site, version string }

// stopLinkedApps stops the live versions of the apps linked to a database
// (not those stopped already), so none writes to it during a restore.
func (s *Service) stopLinkedApps(ctx context.Context, a Actor, db string) []stoppedApp {
	c := s.appControl()
	if c == nil {
		return nil
	}
	links, err := s.store.DatabaseLinksOf(ctx, db)
	if err != nil {
		slog.Warn("reading the apps linked to a database", "database", db, "err", err)
		return nil
	}
	list, _ := c.List(ctx)
	var out []stoppedApp
	for _, l := range links[db] {
		unlock := s.appLock(l.Site)
		inst, err := s.appLiveInstance(ctx, l.Site)
		running := false
		for _, in := range list {
			if in.App == l.Site && in.Version == inst && in.Desired == apps.DesiredRunning {
				running = true
			}
		}
		if err == nil && inst != "" && running {
			if _, err := c.Stop(ctx, l.Site, inst); err != nil {
				slog.Warn("stopping an app for a restore of its database", "site", l.Site, "err", err)
			} else {
				s.record(ctx, a, "app.stop", l.Site, inst)
				out = append(out, stoppedApp{l.Site, inst})
			}
		}
		unlock()
	}
	return out
}

func (s *Service) startLinkedApps(ctx context.Context, a Actor, list []stoppedApp) {
	c := s.appControl()
	for _, x := range list {
		unlock := s.appLock(x.site)
		if _, err := c.Start(ctx, x.site, x.version); err != nil {
			slog.Warn("starting an app again after a restore of its database", "site", x.site, "err", err)
		} else {
			s.record(ctx, a, "app.start", x.site, x.version)
		}
		unlock()
	}
	if len(list) > 0 {
		s.appRouteChanged(ctx)
	}
}
