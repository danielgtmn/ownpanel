package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"regexp"
	"strings"

	backuprepo "github.com/danielgtmn/ownpanel/internal/backup/repo"
	"github.com/danielgtmn/ownpanel/internal/backup/target"
	"github.com/danielgtmn/ownpanel/internal/backup/worker"
	"github.com/danielgtmn/ownpanel/internal/deploy"
	"github.com/danielgtmn/ownpanel/internal/panel"
)

// Versions of a site in the backups (#165). The child that talks to the
// target finds them ("site-versions") and writes one of them as a tar
// stream to restoreFD ("restore-site-version"); the panel unpacks that
// stream like an upload (deploy.Manager.AddRestored), never trusting it.
//
// A site's files are the part "sites" of a backup: sites/<site>/releases/
// <release>/… (see internal/deploy).

// maxSiteVersionRows bounds what "site-versions" reports.
const maxSiteVersionRows = 10000

// siteNameRe is what the child accepts as a site name: it is only used in
// paths inside a backup, but must not leave the site's folder there.
var siteNameRe = regexp.MustCompile(`^[a-z0-9][a-z0-9.-]{0,252}$`)

func checkSiteName(site string) error {
	if !siteNameRe.MatchString(site) || strings.Contains(site, "..") {
		return errors.New("not a valid site name")
	}
	return nil
}

// siteVersions lists, for every backup, the versions of site it holds,
// with how many files and bytes each has.
func siteVersions(ctx context.Context, r *backuprepo.Repo, site string) ([]siteVersionRow, error) {
	if err := checkSiteName(site); err != nil {
		return nil, err
	}
	infos, err := r.Snapshots(ctx)
	if err != nil {
		return nil, err
	}
	siteDir := "sites/" + site
	prefix := siteDir + "/releases/"
	rows := []siteVersionRow{}
	for _, info := range infos {
		s, err := r.Snapshot(ctx, info.ID)
		if err != nil {
			if ctx.Err() != nil {
				return nil, ctx.Err()
			}
			// A backup whose list cannot be read offers no versions; the
			// others still do.
			continue
		}
		byRelease := map[string]int{}
		inSite := false
		for e, err := range s.Entries(ctx) {
			if err != nil {
				if ctx.Err() != nil {
					return nil, ctx.Err()
				}
				break
			}
			if e.Path != siteDir && !strings.HasPrefix(e.Path, siteDir+"/") {
				if inSite {
					// Entries come in tree order: the site's folder is
					// done.
					break
				}
				continue
			}
			inSite = true
			rest, ok := strings.CutPrefix(e.Path, prefix)
			if !ok {
				continue
			}
			release, below, _ := strings.Cut(rest, "/")
			if below == "" {
				if e.Mode.IsDir() && deploy.ValidReleaseID(release) {
					if len(rows) >= maxSiteVersionRows {
						return rows, nil
					}
					byRelease[release] = len(rows)
					rows = append(rows, siteVersionRow{Snapshot: info.ID, SnapshotTime: s.Time, Release: release})
				}
				continue
			}
			i, ok := byRelease[release]
			if !ok || !e.Mode.IsRegular() {
				continue
			}
			rows[i].Files++
			rows[i].Bytes += e.Size
		}
	}
	return rows, nil
}

// restoreSiteVersion writes the files of one version as a tar stream to
// restoreFD, with names relative to the version's folder.
func restoreSiteVersion(ctx context.Context, r *backuprepo.Repo, req targetRequest) error {
	if err := checkSiteName(req.Site); err != nil {
		return err
	}
	if !deploy.ValidReleaseID(req.Release) {
		return errors.New("not a valid version")
	}
	out := os.NewFile(restoreFD, "restore")
	if out == nil {
		return errors.New("no place to write the restored files to")
	}
	defer out.Close()
	if fi, err := out.Stat(); err != nil || fi.Mode()&fs.ModeNamedPipe == 0 {
		return errors.New("no place to write the restored files to")
	}
	dir := "sites/" + req.Site + "/releases/" + req.Release
	sum, err := r.RestoreTar(ctx, req.Snapshot, out, backuprepo.RestoreOptions{Filter: backuprepo.Under(dir), Strip: dir})
	if err != nil {
		return err
	}
	if sum.Files == 0 {
		return &worker.TargetError{Code: worker.CodeNotFound, Msg: "this version is not in the backup"}
	}
	return out.Close()
}

// ---- the panel's side ----

func (childTargets) SiteVersions(ctx context.Context, c target.Config, key, site string) ([]panel.BackupSiteVersion, error) {
	resp, err := runTargetChild(ctx, targetRequest{Op: "site-versions", Target: c, Key: key, Site: site}, nil)
	if err != nil {
		return nil, err
	}
	out := make([]panel.BackupSiteVersion, 0, len(resp.SiteVersions))
	for _, v := range resp.SiteVersions {
		out = append(out, panel.BackupSiteVersion{Snapshot: clean(v.Snapshot), SnapshotTime: v.SnapshotTime,
			Release: clean(v.Release), Files: v.Files, Bytes: v.Bytes})
	}
	return out, nil
}

func (childTargets) RestoreSiteVersion(ctx context.Context, c target.Config, key, snapshot, site, release string, w io.Writer) error {
	_, err := runTargetChildOut(ctx, targetRequest{Op: "restore-site-version", Target: c, Key: key,
		Snapshot: snapshot, Site: site, Release: release}, nil, w)
	if err != nil {
		return fmt.Errorf("restore the version: %w", err)
	}
	return nil
}
