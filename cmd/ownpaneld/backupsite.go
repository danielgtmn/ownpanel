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

// siteVersionScan is what siteVersions found: the rows, how many backups
// could not be read through (their versions may be missing or counted
// short) and whether there were more rows than maxSiteVersionRows.
type siteVersionScan struct {
	Rows      []siteVersionRow
	Unread    int
	Truncated bool
}

// siteVersions lists, for every backup, the versions of site it holds,
// with how many files and bytes each has.
func siteVersions(ctx context.Context, r *backuprepo.Repo, site string) (siteVersionScan, error) {
	scan := siteVersionScan{Rows: []siteVersionRow{}}
	if err := checkSiteName(site); err != nil {
		return scan, err
	}
	infos, err := r.Snapshots(ctx)
	if err != nil {
		return scan, err
	}
	siteDir := "sites/" + site
	prefix := siteDir + "/releases/"
	for _, info := range infos {
		s, err := r.Snapshot(ctx, info.ID)
		if err != nil {
			if ctx.Err() != nil {
				return scan, ctx.Err()
			}
			// A backup whose list cannot be read offers no versions; the
			// others still do. The panel says some may be missing.
			scan.Unread++
			continue
		}
		byRelease := map[string]int{}
		inSite := false
		for e, err := range s.Entries(ctx) {
			if err != nil {
				if ctx.Err() != nil {
					return scan, ctx.Err()
				}
				// What was read of this backup until here is kept, but
				// it may be short.
				scan.Unread++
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
					if len(scan.Rows) >= maxSiteVersionRows {
						scan.Truncated = true
						return scan, nil
					}
					byRelease[release] = len(scan.Rows)
					scan.Rows = append(scan.Rows, siteVersionRow{Snapshot: info.ID, SnapshotTime: s.Time, Release: release})
				}
				continue
			}
			i, ok := byRelease[release]
			if !ok || !e.Mode.IsRegular() {
				continue
			}
			scan.Rows[i].Files++
			scan.Rows[i].Bytes += e.Size
		}
	}
	return scan, nil
}

// restoreSiteVersion writes the files of one version as a tar stream to
// restoreFD, with names relative to the version's folder. A version that
// is there but holds no files gives an empty stream: the panel refuses it
// with its own words (deploy.ErrEmptyArchive).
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
	_, err := r.RestoreTar(ctx, req.Snapshot, out, backuprepo.RestoreOptions{Filter: backuprepo.Under(dir), Strip: dir})
	if errors.Is(err, backuprepo.ErrNothingSelected) {
		return &worker.TargetError{Code: worker.CodeNotFound, Msg: "this version is not in the backup"}
	}
	if err != nil {
		return err
	}
	return out.Close()
}

// ---- the panel's side ----

func (childTargets) SiteVersions(ctx context.Context, c target.Config, key, site string) (panel.BackupSiteScan, error) {
	resp, err := runTargetChild(ctx, targetRequest{Op: "site-versions", Target: c, Key: key, Site: site}, nil)
	if err != nil {
		return panel.BackupSiteScan{}, err
	}
	out := panel.BackupSiteScan{Versions: make([]panel.BackupSiteVersion, 0, len(resp.SiteVersions)),
		Unread: max(resp.SiteVersionsUnread, 0), Truncated: resp.SiteVersionsTruncated}
	for _, v := range resp.SiteVersions {
		out.Versions = append(out.Versions, panel.BackupSiteVersion{Snapshot: clean(v.Snapshot), SnapshotTime: v.SnapshotTime,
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
