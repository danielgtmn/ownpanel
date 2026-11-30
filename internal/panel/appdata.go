package panel

import (
	"archive/tar"
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"slices"
	"strings"
	"time"

	"github.com/danielgtmn/ownpanel/internal/apps"
	"github.com/danielgtmn/ownpanel/internal/apps/appdata"
	"github.com/danielgtmn/ownpanel/internal/backup/target"
	"github.com/danielgtmn/ownpanel/internal/backup/worker"
	"github.com/danielgtmn/ownpanel/internal/store"
)

// The data of app sites (#147). Every app has one data folder on the app
// disk that outlives its versions (the app service keeps it, see
// internal/apps/data.go). Here: who may see and change it, its removal
// with the site, and getting it back from a backup.
//
//   - Whoever may see the site sees how much its data uses and may hold.
//   - Only administrators change the limit.
//   - Whoever may change the site (its owner, administrators; not a
//     read-only token, not one limited to other sites) restores the data
//     from a backup.
//   - Deleting the site deletes the data (the panel asks first).
//
// The data belongs to the app site it was made for: specs carry the id of
// the site's settings row (store.SiteApp.ID) as their DataKey, so a new
// site with the name of a deleted one never gets the deleted one's data;
// the reconcile loop removes such leftovers.

// AppDataRunner is what the panel uses of the app service for the data.
// *apps.Client satisfies it.
type AppDataRunner interface {
	DataList(ctx context.Context) ([]apps.Data, error)
	Data(ctx context.Context, app string) (apps.Data, error)
	SetDataLimit(ctx context.Context, app string, bytes int64) (apps.Data, error)
	RemoveData(ctx context.Context, app string) error
	RestoreData(ctx context.Context, app string, r io.Reader) (apps.Data, error)
}

func (s *Service) appDataRunner() AppDataRunner {
	if s.apps == nil {
		return nil
	}
	r, _ := s.apps.(AppDataRunner)
	return r
}

// AppData is the data of an app site.
type AppData struct {
	// State is "ready", "new" (no version ran yet: no data), "none" (the
	// app service does not know the app yet) or "restoring".
	State      string `json:"state"`
	UsedBytes  int64  `json:"used_bytes"`
	LimitBytes int64  `json:"limit_bytes"`
	Files      int64  `json:"files"`
	FilesLimit int64  `json:"files_limit"`
	// Message says what went wrong last (a restore that failed).
	Message string `json:"message,omitempty"`
	// Path is where the app finds its data.
	Path string `json:"path"`
	// CanSetLimit: the actor may change the limit (administrators);
	// MaxLimitBytes is then the most it can be (what the room for the
	// apps' data has left, plus this app's limit).
	CanSetLimit   bool  `json:"can_set_limit"`
	MaxLimitBytes int64 `json:"max_limit_bytes,omitempty"`
	MinLimitBytes int64 `json:"min_limit_bytes"`
	// CanRestore: the actor may restore it from a backup, and backup
	// targets are set up.
	CanRestore bool `json:"can_restore"`
}

// appDataSite is the app site name for the actor, or an error.
func (s *Service) appDataSite(ctx context.Context, a Actor, name string) (store.Site, AppDataRunner, error) {
	site, err := s.visibleSite(ctx, a, name)
	if err != nil {
		return store.Site{}, nil, err
	}
	if site.Kind != store.SiteKindApp {
		return store.Site{}, nil, errorf(NotFound, "this site does not run as an app, so it has no data")
	}
	r := s.appDataRunner()
	if r == nil {
		return store.Site{}, nil, errorf(Unavailable, "apps are not available on this server")
	}
	return site, r, nil
}

// dataMessage is a message of the app service about an app's data for the
// actor. Administrators get it as it is (cleaned); others only in plain
// words, without the server's paths, settings or units, which the log
// keeps.
func dataMessage(a Actor, msg string) string {
	if a.administers() {
		return cleanDetail(msg)
	}
	switch {
	case strings.Contains(msg, "does not fit"):
		return "The data does not fit within the app's limit: while it is restored it needs room next to the data the app keeps now."
	case strings.Contains(msg, "being copied") || strings.Contains(msg, "being restored") || strings.Contains(msg, "being removed"):
		return "The data of this app is being copied or restored right now; try again in a moment."
	case strings.Contains(msg, "restoring the data failed"):
		return "Restoring the data failed. An administrator finds the reason in the server's log."
	}
	return "The data of this app could not be changed. An administrator finds the reason in the server's log."
}

func dataError(err error) error {
	var ae *apps.Error
	if errors.As(err, &ae) && ae.Status == 507 {
		return errorf(Invalid, "%s", cleanDetail(ae.Message))
	}
	return appError(err)
}

// SiteAppData returns the data of an app site.
func (s *Service) SiteAppData(ctx context.Context, a Actor, name string) (AppData, error) {
	site, r, err := s.appDataSite(ctx, a, name)
	if err != nil {
		return AppData{}, err
	}
	qctx, cancel := context.WithTimeout(ctx, buildStatusTimeout)
	defer cancel()
	d, err := r.Data(qctx, site.Name)
	out := AppData{Path: apps.DataPath, MinLimitBytes: apps.MinDataBytes}
	if _, ok := s.backups.cfg.Targets.(BackupAppData); ok && a.canChangeSite(site) {
		out.CanRestore = s.backupCover(ctx).Any
	}
	switch {
	case apps.IsNotFound(err):
		out.State = "none"
	case err != nil:
		return AppData{}, dataError(err)
	default:
		out.State, out.UsedBytes, out.LimitBytes, out.Files, out.FilesLimit =
			d.State, d.UsedBytes, d.LimitBytes, d.Files, d.FilesLimit
		if d.Message != "" {
			out.Message = dataMessage(a, d.Message)
		}
	}
	if a.administers() && out.LimitBytes > 0 {
		out.CanSetLimit = true
		if st, err := s.appRunner().Status(qctx); err == nil {
			out.MaxLimitBytes = max(st.DataBytes-st.DataAssignedBytes+out.LimitBytes, out.LimitBytes)
		}
	}
	return out, nil
}

// canChangeSite: the actor may change the site (and so restore its data).
func (a Actor) canChangeSite(site store.Site) bool {
	return a.canSee(site) && !a.ReadOnly
}

// SetSiteAppDataLimit changes how much an app site's data may hold.
// Administrators only.
func (s *Service) SetSiteAppDataLimit(ctx context.Context, a Actor, name string, limit int64) (AppData, error) {
	site, r, err := s.appDataSite(ctx, a, name)
	if err != nil {
		return AppData{}, err
	}
	if err := needWrite(a); err != nil {
		return AppData{}, err
	}
	if !a.administers() {
		return AppData{}, errorf(Forbidden, "only administrators change how much data an app may keep")
	}
	if limit < apps.MinDataBytes {
		return AppData{}, errorf(Invalid, "an app may keep at least %d MB of data", apps.MinDataBytes>>20)
	}
	if _, err := r.SetDataLimit(ctx, site.Name, limit); err != nil {
		return AppData{}, dataError(err)
	}
	s.record(ctx, a, "site.app-data-limit", site.Name, fmt.Sprintf("%d MB", (limit+1<<20-1)>>20))
	return s.SiteAppData(ctx, a, name)
}

// removeAppDataOf removes the data of a deleted app site (after its
// versions; the reconcile loop catches what fails here).
func (s *Service) removeAppDataOf(ctx context.Context, site string) {
	r := s.appDataRunner()
	if r == nil {
		return
	}
	ctx = context.WithoutCancel(ctx)
	// The reconcile loop may be removing it at the same moment (the app
	// service then answers "busy"): wait for that, so the data is gone
	// when the site's delete returns.
	deadline := time.Now().Add(appDataRemoveWait)
	for {
		err := r.RemoveData(ctx, site)
		var ae *apps.Error
		switch {
		case err == nil || apps.IsNotFound(err):
			return
		case errors.As(err, &ae) && ae.Status == 409 && time.Now().Before(deadline):
			time.Sleep(appPoll)
			continue
		}
		slog.Warn("removing the data of a deleted app; it is tried again", "site", site, "err", err)
		return
	}
}

// appDataRemoveWait bounds how long deleting a site waits for its app's
// data to go.
var appDataRemoveWait = 2 * time.Minute

// reconcileAppData removes data the app service keeps for apps whose site
// (or database, dbKeys: name → the key of its data) is gone, or that
// belongs to an earlier site or database of the same name.
func (s *Service) reconcileAppData(ctx context.Context, appSites map[string]store.Site, sets map[string]store.SiteApp, dbKeys map[string]string) {
	r := s.appDataRunner()
	if r == nil {
		return
	}
	list, err := r.DataList(ctx)
	if err != nil {
		return
	}
	for _, d := range list {
		_, isApp := appSites[d.App]
		set, hasSet := sets[d.App]
		stale := !isApp || (hasSet && d.Key != "" && set.ID != "" && d.Key != set.ID) ||
			(hasSet && d.Key == "" && keylessOlder(d, set))
		if key, isDB := dbKeys[d.App]; isDB {
			// Data of databases always has a key (#241).
			stale = d.Key != key
		}
		if !stale || d.State == apps.DataRestoring {
			continue
		}
		unlock := s.appLock(d.App)
		err := r.RemoveData(ctx, d.App)
		unlock()
		if err != nil && !apps.IsNotFound(err) {
			slog.Debug("the data of a removed app is not removed yet", "app", d.App, "err", err)
			continue
		}
		slog.Info("removed the data of an app whose site or database is gone", "app", d.App)
	}
}

// keylessOlder: data without a key that is older than the app site (an
// earlier site's of the same name, from before keys existed).
func keylessOlder(d apps.Data, set store.SiteApp) bool {
	if set.CreatedAt.IsZero() {
		return false
	}
	at, err := time.Parse(time.RFC3339, d.CreatedAt)
	return err == nil && at.Unix() < set.CreatedAt.Unix()
}

// BackupAppData is what the panel needs of the backup targets for the
// data of apps (cmd/ownpaneld's childTargets).
type BackupAppData interface {
	// AppDataBackups lists the backups on the target that hold the data
	// of app; with backup set, only that one is read (none listed: it is
	// not there or does not hold the data).
	AppDataBackups(ctx context.Context, t target.Config, key, app, backup string) (BackupAppDataScan, error)
	// RestoreAppData writes the data of app in a backup to w as its data
	// stream (apps.PathData). Untrusted.
	RestoreAppData(ctx context.Context, t target.Config, key, backup, app string, w io.Writer) error
}

// BackupAppDataScan is what AppDataBackups found on one target.
type BackupAppDataScan struct {
	Backups []BackupAppDataRow
	// Unread is how many backups could not be read through.
	Unread int
}

// BackupAppDataRow is one backup that holds an app's data.
type BackupAppDataRow struct {
	Snapshot     string
	SnapshotTime time.Time
	Files, Bytes int64
	// Key is the key the data names: whose data it is.
	Key string
}

// AppDataBackup is a backup that holds an app site's data.
type AppDataBackup struct {
	Target     string    `json:"target"`
	TargetName string    `json:"target_name"`
	Backup     string    `json:"backup"`
	BackupTime time.Time `json:"backup_time"`
	Files      int64     `json:"files"`
	Bytes      int64     `json:"bytes"`
}

// AppDataBackups is what SiteAppDataBackups found, newest first.
type AppDataBackups struct {
	Backups  []AppDataBackup     `json:"backups"`
	Problems []SiteBackupProblem `json:"problems"`
	// Excluded: the site is left out of backups, so backups made since
	// hold none of its data.
	Excluded bool `json:"excluded"`
}

// RestoreAppDataInput chooses the backup to restore an app's data from.
type RestoreAppDataInput struct {
	Target string `json:"target"`
	Backup string `json:"backup"`
}

// needAppDataRestore: the actor may restore the site's data.
func (s *Service) needAppDataRestore(ctx context.Context, a Actor, name string) (store.Site, AppDataRunner, BackupAppData, error) {
	site, r, err := s.appDataSite(ctx, a, name)
	if err != nil {
		return store.Site{}, nil, nil, err
	}
	if err := needWrite(a); err != nil {
		return store.Site{}, nil, nil, err
	}
	if !a.canChangeSite(site) {
		return store.Site{}, nil, nil, errorf(Forbidden, "this access token cannot change this site")
	}
	b, _ := s.backups.cfg.Targets.(BackupAppData)
	return site, r, b, nil
}

// SiteAppDataBackups lists the backups of every target that hold the data
// of an app site, made since the site was created.
func (s *Service) SiteAppDataBackups(ctx context.Context, a Actor, name string) (AppDataBackups, error) {
	out := AppDataBackups{Backups: []AppDataBackup{}, Problems: []SiteBackupProblem{}}
	site, _, targets, err := s.needAppDataRestore(ctx, a, name)
	if err != nil {
		return out, err
	}
	out.Excluded = site.BackupExcluded
	open, since := backupVersionsOpen(a, site)
	if targets == nil || s.secrets == nil || !open {
		return out, nil
	}
	set, err := s.store.SiteApp(ctx, site.Name)
	if err != nil {
		return out, storeError(err)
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
	if !s.siteJobs.start("scan data " + site.Name) {
		return out, errorf(Conflict, "the backups of this app are being looked through already; try again when that is done")
	}
	defer s.siteJobs.done("scan data " + site.Name)
	for _, t := range list {
		c, err := s.backupConfig(t)
		if err != nil {
			out.Problems = append(out.Problems, SiteBackupProblem{Target: t.ID, TargetName: t.Name, Error: "the settings of this target could not be read"})
			continue
		}
		lctx, cancel := context.WithTimeout(ctx, backupListTimeout)
		scan, err := targets.AppDataBackups(lctx, c, key, site.Name, "")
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
			out.Problems = append(out.Problems, SiteBackupProblem{Target: t.ID, TargetName: t.Name, Error: "this target does not back up sites and the data of apps"})
		case scan.Unread > 0:
			out.Problems = append(out.Problems, SiteBackupProblem{Target: t.ID, TargetName: t.Name,
				Error: "some backups on this target could not be read through, so backups of the data may be missing"})
		}
		for _, b := range scan.Backups {
			if !appDataOfSite(b, set, since) {
				continue
			}
			out.Backups = append(out.Backups, AppDataBackup{Target: t.ID, TargetName: t.Name, Backup: b.Snapshot,
				BackupTime: b.SnapshotTime, Files: b.Files, Bytes: b.Bytes})
		}
	}
	slices.SortFunc(out.Backups, func(x, y AppDataBackup) int { return y.BackupTime.Compare(x.BackupTime) })
	return out, nil
}

// appDataOfSite: a backup's data belongs to the app site: it names the
// key of the site's app settings (new for every site, also one with the
// name of a deleted one), and the backup was made after the site was
// created (since; zero when that is not known, see backupVersionsOpen).
func appDataOfSite(b BackupAppDataRow, set store.SiteApp, since time.Time) bool {
	return backupSnapshotRe.MatchString(b.Snapshot) && b.Files >= 0 && b.Bytes >= 0 &&
		set.ID != "" && b.Key == set.ID && (since.IsZero() || !b.SnapshotTime.Before(since.Add(time.Second)))
}

// RestoreSiteAppData replaces the data of an app site with its data in a
// backup. The app's versions stop for the moment the data is swapped and
// start again; nobody can make a version live meanwhile.
func (s *Service) RestoreSiteAppData(ctx context.Context, a Actor, name string, in RestoreAppDataInput) (AppData, error) {
	site, r, targets, err := s.needAppDataRestore(ctx, a, name)
	if err != nil {
		return AppData{}, err
	}
	if !backupSnapshotRe.MatchString(in.Backup) {
		return AppData{}, errorf(Invalid, "choose the backup to restore the data from")
	}
	if targets == nil || s.secrets == nil {
		return AppData{}, errorf(NotFound, "backup target not found")
	}
	open, since := backupVersionsOpen(a, site)
	if !open {
		return AppData{}, errorf(NotFound, "the data of this app is not in that backup")
	}
	set, err := s.store.SiteApp(ctx, site.Name)
	if err != nil {
		return AppData{}, storeError(err)
	}
	t, err := s.store.BackupTarget(ctx, in.Target)
	if err != nil {
		if e := storeError(err); KindOf(e) == NotFound {
			return AppData{}, errorf(NotFound, "backup target not found")
		}
		return AppData{}, storeError(err)
	}
	c, err := s.backupConfig(t)
	if err != nil {
		return AppData{}, newError(Internal, err)
	}
	k, _, err := s.backupRecoveryKey(ctx, false)
	if err != nil {
		return AppData{}, newError(Internal, err)
	}
	key := k.Reveal()
	// The backup must be one the list offers: of this site (its key) and
	// made since it exists, by the target's own word, not the request's.
	// Only that backup is read.
	lctx, lcancel := context.WithTimeout(ctx, backupListTimeout)
	scan, err := targets.AppDataBackups(lctx, c, key, site.Name, in.Backup)
	lcancel()
	if err != nil {
		if ctx.Err() != nil {
			return AppData{}, ctx.Err()
		}
		return AppData{}, backupFailure(err, c, key)
	}
	if !slices.ContainsFunc(scan.Backups, func(b BackupAppDataRow) bool { return b.Snapshot == in.Backup && appDataOfSite(b, set, since) }) {
		if site.BackupExcluded {
			return AppData{}, errorf(NotFound, "the data of this app is not in that backup: the site is left out of backups")
		}
		return AppData{}, errorf(NotFound, "the data of this app is not in that backup")
	}
	if !s.siteJobs.start("restore data " + site.Name) {
		return AppData{}, errorf(Conflict, "the data of this app is being restored already; try again when that is done")
	}
	defer s.siteJobs.done("restore data " + site.Name)
	unlock := s.appLock(site.Name)
	defer unlock()

	rctx, cancel := context.WithTimeout(ctx, apps.DataStreamTimeout)
	defer cancel()
	// target → check → app service, through two pipes; nothing is
	// written by the panel itself.
	fromTarget, toCheck := io.Pipe()
	fromCheck, toService := io.Pipe()
	var childErr, checkErr error
	done := make(chan struct{}, 2)
	go func() {
		childErr = targets.RestoreAppData(rctx, c, key, in.Backup, site.Name, toCheck)
		toCheck.CloseWithError(childErr)
		done <- struct{}{}
	}()
	go func() {
		tw := tar.NewWriter(toService)
		_, checkErr = appdata.Check(fromTarget, tw, appdata.CheckOptions{From: site.Name, To: site.Name, Key: set.ID})
		if checkErr == nil {
			checkErr = tw.Close()
		}
		fromTarget.CloseWithError(errors.New("checked"))
		toService.CloseWithError(checkErr)
		done <- struct{}{}
	}()
	_, rerr := r.RestoreData(rctx, site.Name, fromCheck)
	fromCheck.CloseWithError(errors.New("stopped"))
	cancel()
	<-done
	<-done
	// The app service's own answer (it refused the data, e.g. it does not
	// fit) is the reason: the target and the check then only saw their
	// pipe closed.
	var serviceAnswer *apps.Error
	answered := errors.As(rerr, &serviceAnswer)
	switch {
	case rerr == nil:
	case ctx.Err() != nil:
		return AppData{}, ctx.Err()
	case answered:
		s.record(ctx, a, "site.app-data-restore-failed", site.Name, t.Name)
		if !a.administers() {
			slog.Warn("restoring the data of an app failed", "site", site.Name, "err", rerr)
			return AppData{}, &Error{Kind: KindOf(dataError(rerr)), Msg: dataMessage(a, rerr.Error()), Err: rerr}
		}
		return AppData{}, dataError(rerr)
	case childErr != nil && worker.CodeOf(childErr) == worker.CodeNotFound:
		if site.BackupExcluded {
			return AppData{}, errorf(NotFound, "the data of this app is not in that backup: the site is left out of backups")
		}
		return AppData{}, errorf(NotFound, "the data of this app is not in that backup")
	case childErr != nil && !errors.Is(rerr, childErr):
		return AppData{}, backupFailure(childErr, c, key)
	case checkErr != nil:
		logTargetError("the data of an app in a backup cannot be restored", "", checkErr.Error(), c, key, "site", site.Name)
		return AppData{}, errorf(Invalid, "the data in that backup cannot be restored: %s", cleanDetail(checkErr.Error()))
	default:
		s.record(ctx, a, "site.app-data-restore-failed", site.Name, t.Name)
		if !a.administers() {
			slog.Warn("restoring the data of an app failed", "site", site.Name, "err", rerr)
			return AppData{}, &Error{Kind: KindOf(dataError(rerr)), Msg: dataMessage(a, rerr.Error()), Err: rerr}
		}
		return AppData{}, dataError(rerr)
	}
	slog.Info("restored the data of an app from a backup", "site", site.Name, "backup", in.Backup)
	s.record(ctx, a, "site.app-data-restored", site.Name, in.Backup+" ("+t.Name+")")
	return s.SiteAppData(ctx, a, name)
}
