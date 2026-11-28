package panel

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"regexp"
	"slices"
	"time"

	"github.com/danielgtmn/ownpanel/internal/backup/worker"
	"github.com/danielgtmn/ownpanel/internal/deploy"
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

// SiteBackupVersions is what SiteBackupVersions found.
type SiteBackupVersions struct {
	Versions []SiteBackupVersion `json:"versions"`
	Problems []SiteBackupProblem `json:"problems"`
}

// RestoreSiteVersionInput chooses the version to restore.
type RestoreSiteVersionInput struct {
	Target  string `json:"target"`
	Backup  string `json:"backup"`
	Version string `json:"version"`
}

// needSiteRestore: the actor may publish versions of the site.
func (s *Service) needSiteRestore(ctx context.Context, a Actor, name string) (string, error) {
	site, err := s.visibleSite(ctx, a, name)
	if err != nil {
		return "", err
	}
	if err := needWrite(a); err != nil {
		return "", err
	}
	return site.Name, nil
}

// siteBackupsAvailable: there are backup targets the panel can look in.
func (s *Service) siteBackupsAvailable(ctx context.Context) bool {
	if s.backups.cfg.Targets == nil || s.secrets == nil {
		return false
	}
	list, err := s.store.BackupTargets(ctx)
	return err == nil && len(list) > 0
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
	site, err := s.needSiteRestore(ctx, a, name)
	if err != nil {
		return out, err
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
		found, err := targets.SiteVersions(lctx, c, key, site)
		cancel()
		if err != nil {
			if ctx.Err() != nil {
				return out, ctx.Err()
			}
			out.Problems = append(out.Problems, SiteBackupProblem{Target: t.ID, TargetName: t.Name, Error: backupFailure(err, c, key).Msg})
			continue
		}
		for _, v := range found {
			if !deploy.ValidReleaseID(v.Release) || !backupSnapshotRe.MatchString(v.Snapshot) || v.Files < 0 || v.Bytes < 0 || have[v.Release] {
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
	site, err := s.needSiteRestore(ctx, a, name)
	if err != nil {
		return Publication{}, err
	}
	if !deploy.ValidReleaseID(in.Version) {
		return Publication{}, errorf(Invalid, "choose a version to restore")
	}
	if !backupSnapshotRe.MatchString(in.Backup) {
		return Publication{}, errorf(Invalid, "choose the backup to restore it from")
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
	case childErr != nil && errors.Is(derr, childErr):
		if worker.CodeOf(childErr) == worker.CodeNotFound {
			return Publication{}, errorf(NotFound, "this version is not in that backup (it may have been removed meanwhile)")
		}
		if errors.Is(childErr, context.DeadlineExceeded) || errors.Is(rctx.Err(), context.DeadlineExceeded) {
			return Publication{}, errorf(Unavailable, "restoring the version took too long")
		}
		return Publication{}, backupFailure(childErr, c, key)
	case errors.Is(derr, deploy.ErrBadArchive):
		// What the unpacking refused (a link, a file name or size beyond
		// what a site may hold) is in the log, with the file's name.
		logTargetError("a version in a backup cannot be restored", "", derr.Error(), c, key, "site", site, "version", in.Version)
		return Publication{}, &Error{Kind: Invalid, Err: derr,
			Msg: "this version in the backup cannot be restored: it holds something a published site cannot hold, such as a link or more or larger files than allowed"}
	default:
		if ctx.Err() != nil {
			return Publication{}, ctx.Err()
		}
		return Publication{}, newError(Internal, derr)
	}
	slog.Info("restored a version from a backup", "site", site, "release", id, "from", in.Version, "backup", in.Backup)
	s.record(ctx, a, "site.restore-version", site, id+" from "+in.Version+" ("+t.Name+")")
	st, err := s.store.Site(ctx, site)
	if err != nil {
		return Publication{}, storeError(err)
	}
	p := Publication{Site: s.view(st), Release: id, Live: false, PreviewURL: s.previewURL(site, id)}
	if s.previewsServed() {
		return p, s.syncSaved(ctx)
	}
	return p, nil
}
