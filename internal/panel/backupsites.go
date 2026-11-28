package panel

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"regexp"
	"slices"
	"sync"
	"time"

	"github.com/danielgtmn/ownpanel/internal/backup/worker"
	"github.com/danielgtmn/ownpanel/internal/deploy"
	"github.com/danielgtmn/ownpanel/internal/store"
)

// Versions of a site that are in a backup but no longer on the server
// (#165). Whoever may publish a version of a site may list them and
// restore one; others get "not found" for the site. Restoring adds the
// version as a new one that is not live (deploy.Manager.AddRestored); it
// is made live like any other.
//
// The panel reaches the targets through BackupTargets (the child process
// that talks to them, running as the panel's own user; root is never
// involved). What comes back is untrusted: ids are checked here, the files
// are unpacked like an upload.
//
// A site name can be used again once the site is deleted, and the backups
// still hold the versions of the earlier site under that name. So a site
// offers only the versions published at or after it was created (their id
// starts with the time). Sites whose creation time is not known offer
// their versions only to admins (unrestricted), who may see every site.

// backupRestoreTimeout bounds restoring one version.
const backupRestoreTimeout = time.Hour

// backupSnapshotRe is what a backup's id may look like when it comes from
// a target or a request (internal/backup/repo: "<UTC time>-<hex>").
var backupSnapshotRe = regexp.MustCompile(`^[0-9A-Za-z][0-9A-Za-z-]{0,99}$`)

// BackupSiteVersion is a version of a site in one backup, as
// BackupTargets.SiteVersions found it.
type BackupSiteVersion struct {
	Snapshot     string
	SnapshotTime time.Time
	Release      string
	Files, Bytes int64
}

// SiteBackupVersion is a version of a site that a backup holds and the
// server does not.
type SiteBackupVersion struct {
	// ID is the id the version had on the server.
	ID string `json:"id"`
	// PublishedAt is when it was published (from its id); omitted if the id
	// does not tell.
	PublishedAt *time.Time `json:"published_at,omitempty"`
	// Target, TargetName and Backup say where it is: the newest backup
	// that holds it.
	Target     string    `json:"target"`
	TargetName string    `json:"target_name"`
	Backup     string    `json:"backup"`
	BackupTime time.Time `json:"backup_time"`
	Files      int64     `json:"files"`
	Bytes      int64     `json:"bytes"`
}

// SiteBackupProblem is a target whose backups could not be looked at.
type SiteBackupProblem struct {
	Target     string `json:"target"`
	TargetName string `json:"target_name"`
	Error      string `json:"error"`
}

// BackupSiteScan is what BackupTargets.SiteVersions found on one target.
type BackupSiteScan struct {
	Versions []BackupSiteVersion
	// Unread is how many backups could not be read through, so versions
	// in them may be missing; Truncated means there were more versions
	// than could be listed.
	Unread    int
	Truncated bool
}

// SiteBackupVersions is what SiteBackupVersions found. Excluded: the site
// is left out of backups, so backups made since hold none of its versions.
type SiteBackupVersions struct {
	Versions []SiteBackupVersion `json:"versions"`
	Problems []SiteBackupProblem `json:"problems"`
	Excluded bool                `json:"excluded"`
}

// RestoreSiteVersionInput chooses the version to restore.
type RestoreSiteVersionInput struct {
	Target  string `json:"target"`
	Backup  string `json:"backup"`
	Version string `json:"version"`
}

// needSiteRestore: the actor may publish versions of the site.
func (s *Service) needSiteRestore(ctx context.Context, a Actor, name string) (store.Site, error) {
	site, err := s.visibleSite(ctx, a, name)
	if err != nil {
		return store.Site{}, err
	}
	if err := needWrite(a); err != nil {
		return store.Site{}, err
	}
	return site, nil
}

// backupVersionsOpen says whether the actor may see the versions of site
// in the backups at all, and from when on versions are the site's own
// (zero: all of them, for a site whose creation time is not known).
func backupVersionsOpen(a Actor, site store.Site) (bool, time.Time) {
	if site.CreatedAt.IsZero() {
		return a.administers(), time.Time{}
	}
	return true, site.CreatedAt
}

// ownVersion: a version with this id belongs to the site as it is since
// since (see backupVersionsOpen). An id that does not tell its time is
// not taken when there is a time to compare with. Creation times are kept
// in whole seconds and version ids in milliseconds, so versions from the
// site's first second are not taken: one of an earlier site of the same
// name could fall into that second.
func ownVersion(id string, since time.Time) bool {
	if since.IsZero() {
		return true
	}
	pt := deploy.ReleaseTime(id)
	return !pt.IsZero() && !pt.Before(since.Add(time.Second))
}

// siteJobs keeps at most one scan of the backups and one restore per site
// in flight: both are long and load the target, and two restores of the
// same version would add it twice.
type siteJobs struct {
	mu   sync.Mutex
	busy map[string]bool
}

// start marks the job key as running; false if it runs already.
func (j *siteJobs) start(key string) bool {
	j.mu.Lock()
	defer j.mu.Unlock()
	if j.busy[key] {
		return false
	}
	if j.busy == nil {
		j.busy = map[string]bool{}
	}
	j.busy[key] = true
	return true
}

func (j *siteJobs) done(key string) {
	j.mu.Lock()
	defer j.mu.Unlock()
	delete(j.busy, key)
}

// siteBackupsAvailable: there are backup targets the panel can look in,
// and at least one of them backs up the files of sites.
func (s *Service) siteBackupsAvailable(ctx context.Context) bool {
	if s.backups.cfg.Targets == nil || s.secrets == nil {
		return false
	}
	list, err := s.store.BackupTargets(ctx)
	if err != nil {
		return false
	}
	return slices.ContainsFunc(list, func(t store.BackupTarget) bool { return worker.HasPart(targetParts(t), worker.PartSites) })
}

// onServer is the set of versions of a site that are on the server: kept
// releases and the versions they were restored from.
func (s *Service) onServer(site string) map[string]bool {
	have := map[string]bool{}
	for _, r := range s.deploys.Releases(site) {
		have[r] = true
		if from := s.deploys.RestoredFrom(site, r); from != "" {
			have[from] = true
		}
	}
	return have
}

// SiteBackupVersions lists the versions of a site that are in the backups
// of any target but not on the server, newest first; each once, with the
// newest backup that holds it. Targets that cannot be read are reported in
// Problems; the others are listed all the same.
func (s *Service) SiteBackupVersions(ctx context.Context, a Actor, name string) (SiteBackupVersions, error) {
	out := SiteBackupVersions{Versions: []SiteBackupVersion{}, Problems: []SiteBackupProblem{}}
	st, err := s.needSiteRestore(ctx, a, name)
	if err != nil {
		return out, err
	}
	site := st.Name
	out.Excluded = st.BackupExcluded
	open, since := backupVersionsOpen(a, st)
	if !open {
		return out, nil
	}
	targets := s.backups.cfg.Targets
	if targets == nil || s.secrets == nil {
		return out, nil
	}
	list, err := s.store.BackupTargets(ctx)
	if err != nil {
		return out, storeError(err)
	}
	if len(list) == 0 {
		return out, nil
	}
	k, _, err := s.backupRecoveryKey(ctx, false)
	if err != nil {
		return out, newError(Internal, err)
	}
	key := k.Reveal()
	if !s.siteJobs.start("scan " + site) {
		return out, errorf(Conflict, "the backups of this site are being looked through already; try again when that is done")
	}
	defer s.siteJobs.done("scan " + site)
	have := s.onServer(site)
	best := map[string]SiteBackupVersion{}
	for _, t := range list {
		c, err := s.backupConfig(t)
		if err != nil {
			slog.Error("backup target", "target", t.ID, "err", err)
			out.Problems = append(out.Problems, SiteBackupProblem{Target: t.ID, TargetName: t.Name, Error: "the settings of this target could not be read"})
			continue
		}
		lctx, cancel := context.WithTimeout(ctx, backupListTimeout)
		scan, err := targets.SiteVersions(lctx, c, key, site)
		cancel()
		if err != nil {
			if ctx.Err() != nil {
				return out, ctx.Err()
			}
			out.Problems = append(out.Problems, SiteBackupProblem{Target: t.ID, TargetName: t.Name, Error: backupFailure(err, c, key).Msg})
			continue
		}
		switch {
		case len(scan.Versions) == 0 && !worker.HasPart(targetParts(t), worker.PartSites):
			out.Problems = append(out.Problems, SiteBackupProblem{Target: t.ID, TargetName: t.Name,
				Error: "this target does not back up the files of sites"})
		case scan.Unread > 0:
			out.Problems = append(out.Problems, SiteBackupProblem{Target: t.ID, TargetName: t.Name,
				Error: "some backups on this target could not be read through, so versions in them may be missing"})
		case scan.Truncated:
			out.Problems = append(out.Problems, SiteBackupProblem{Target: t.ID, TargetName: t.Name,
				Error: "this target holds more versions of the site than can be listed, so some are missing"})
		}
		for _, v := range scan.Versions {
			if !deploy.ValidReleaseID(v.Release) || !backupSnapshotRe.MatchString(v.Snapshot) || v.Files < 0 || v.Bytes < 0 ||
				have[v.Release] || !ownVersion(v.Release, since) {
				continue
			}
			if old, ok := best[v.Release]; ok && !v.SnapshotTime.After(old.BackupTime) {
				continue
			}
			sv := SiteBackupVersion{ID: v.Release, Target: t.ID, TargetName: t.Name, Backup: v.Snapshot,
				BackupTime: v.SnapshotTime, Files: v.Files, Bytes: v.Bytes}
			if pt := deploy.ReleaseTime(v.Release); !pt.IsZero() {
				sv.PublishedAt = &pt
			}
			best[v.Release] = sv
		}
	}
	for _, v := range best {
		out.Versions = append(out.Versions, v)
	}
	slices.SortFunc(out.Versions, func(x, y SiteBackupVersion) int {
		if c := y.publishedOrBackup().Compare(x.publishedOrBackup()); c != 0 {
			return c
		}
		if x.ID > y.ID {
			return -1
		}
		if x.ID < y.ID {
			return 1
		}
		return 0
	})
	return out, nil
}

func (v SiteBackupVersion) publishedOrBackup() time.Time {
	if v.PublishedAt != nil {
		return *v.PublishedAt
	}
	return v.BackupTime
}

// RestoreSiteVersion gets a version of a site back from a backup. It is
// added as a new version that is not live, like a version published
// without making it live; the person makes it live with MakeLive.
func (s *Service) RestoreSiteVersion(ctx context.Context, a Actor, name string, in RestoreSiteVersionInput) (Publication, error) {
	st, err := s.needSiteRestore(ctx, a, name)
	if err != nil {
		return Publication{}, err
	}
	site := st.Name
	if !deploy.ValidReleaseID(in.Version) {
		return Publication{}, errorf(Invalid, "choose a version to restore")
	}
	if !backupSnapshotRe.MatchString(in.Backup) {
		return Publication{}, errorf(Invalid, "choose the backup to restore it from")
	}
	if open, since := backupVersionsOpen(a, st); !open || !ownVersion(in.Version, since) {
		// A version of an earlier site of that name, or one of a site
		// only admins may restore from: as if it were not there.
		return Publication{}, errorf(NotFound, "this version is not in that backup")
	}
	targets := s.backups.cfg.Targets
	if targets == nil || s.secrets == nil {
		return Publication{}, errorf(NotFound, "backup target not found")
	}
	t, err := s.store.BackupTarget(ctx, in.Target)
	if err != nil {
		if e := storeError(err); KindOf(e) == NotFound {
			return Publication{}, errorf(NotFound, "backup target not found")
		}
		return Publication{}, storeError(err)
	}
	if !s.siteJobs.start("restore " + site) {
		return Publication{}, errorf(Conflict, "a version of this site is being restored already; try again when that is done")
	}
	defer s.siteJobs.done("restore " + site)
	if s.onServer(site)[in.Version] {
		return Publication{}, errorf(Conflict, "this version is on the server already")
	}
	c, err := s.backupConfig(t)
	if err != nil {
		return Publication{}, newError(Internal, err)
	}
	k, _, err := s.backupRecoveryKey(ctx, false)
	if err != nil {
		return Publication{}, newError(Internal, err)
	}
	key := k.Reveal()

	rctx, cancel := context.WithTimeout(ctx, backupRestoreTimeout)
	defer cancel()
	pr, pw := io.Pipe()
	var childErr error
	done := make(chan struct{})
	go func() {
		defer close(done)
		childErr = targets.RestoreSiteVersion(rctx, c, key, in.Backup, site, in.Version, pw)
		pw.CloseWithError(childErr)
	}()
	id, derr := s.deploys.AddRestored(rctx, site, pr, in.Version)
	if derr != nil {
		// Unpacking stopped: the child's writes fail from now on.
		pr.CloseWithError(derr)
		cancel()
	}
	<-done
	switch {
	case derr == nil:
	case ctx.Err() != nil:
		// The person went away (the request ended): not the target's
		// fault, nothing to report.
		return Publication{}, ctx.Err()
	case childErr != nil && errors.Is(derr, childErr):
		if worker.CodeOf(childErr) == worker.CodeNotFound {
			if st.BackupExcluded {
				return Publication{}, errorf(NotFound, "this version is not in that backup: the site is left out of backups")
			}
			return Publication{}, errorf(NotFound, "this version is not in that backup (it may have been removed meanwhile)")
		}
		if errors.Is(childErr, context.DeadlineExceeded) || errors.Is(rctx.Err(), context.DeadlineExceeded) {
			return Publication{}, errorf(Unavailable, "restoring the version took too long")
		}
		return Publication{}, backupFailure(childErr, c, key)
	case errors.Is(derr, deploy.ErrEmptyArchive):
		return Publication{}, &Error{Kind: Invalid, Err: derr,
			Msg: "this version in the backup holds no files that can be restored"}
	case errors.Is(derr, deploy.ErrBadArchive):
		// What the unpacking refused (a link, a file name or size beyond
		// what a site may hold) is in the log, with the file's name.
		logTargetError("a version in a backup cannot be restored", "", derr.Error(), c, key, "site", site, "version", in.Version)
		return Publication{}, &Error{Kind: Invalid, Err: derr,
			Msg: "this version in the backup cannot be restored: it holds something a published site cannot hold, such as a link or more or larger files than allowed"}
	default:
		return Publication{}, newError(Internal, derr)
	}
	slog.Info("restored a version from a backup", "site", site, "release", id, "from", in.Version, "backup", in.Backup)
	s.record(ctx, a, "site.restore-version", site, id+" from "+in.Version+" ("+t.Name+")")
	st, err = s.store.Site(ctx, site)
	if err != nil {
		return Publication{}, storeError(err)
	}
	p := Publication{Site: s.view(st), Release: id, Live: false, PreviewURL: s.previewURL(site, id)}
	if s.previewsServed() {
		return p, s.syncSaved(ctx)
	}
	return p, nil
}
