package panel

import (
	"context"
	"slices"

	"github.com/danielgtmn/ownpanel/internal/backup/worker"
)

// Sites left out of every backup (#179). Whoever may change a site's
// settings may leave it out (its owner, admins; not a read-only token, nor
// a token limited to other sites). What is left out goes to the backup
// service with the job (worker.Job.ExcludeSites): a site's files
// (sites/<name>/). Backups made before stay as they are.

// SetSiteBackupExcluded sets whether a site's files are left out of every
// backup, and returns the site.
func (s *Service) SetSiteBackupExcluded(ctx context.Context, a Actor, name string, excluded bool) (Site, error) {
	site, err := s.visibleSite(ctx, a, name)
	if err != nil {
		return Site{}, err
	}
	if err := needWrite(a); err != nil {
		return Site{}, err
	}
	if site.BackupExcluded != excluded {
		b := s.backups
		b.mu.Lock()
		if err := s.exclusionRoom(ctx, excluded); err != nil {
			b.mu.Unlock()
			return Site{}, err
		}
		if err := s.backupJobFits(ctx, func(j *worker.Job) { j.ExcludeSites = exclusionChange(j.ExcludeSites, site.Name, excluded) }); err != nil {
			b.mu.Unlock()
			return Site{}, err
		}
		if err := s.store.SetSiteBackupExcluded(ctx, site.Name, excluded); err != nil {
			b.mu.Unlock()
			return Site{}, storeError(err)
		}
		s.writeBackupJobLocked(ctx)
		b.mu.Unlock()
		s.record(ctx, a, "site.backup_excluded", site.Name, exclusionDetail(excluded))
	}
	return s.Site(ctx, a, site.Name)
}

// maxExcluded is how many sites can be left out (a variable for tests).
var maxExcluded = worker.MaxExcluded

// exclusionRoom refuses leaving one more site out when the backup job
// can't take it (maxExcluded). Called with backups.mu held, so two changes
// can't both take the last place.
func (s *Service) exclusionRoom(ctx context.Context, excluded bool) error {
	if !excluded {
		return nil
	}
	sites, err := s.store.BackupExclusionCount(ctx)
	if err != nil {
		return storeError(err)
	}
	if sites >= maxExcluded {
		return errorf(Conflict, "%d sites are left out of backups already, the most there can be; take one in again first", sites)
	}
	return nil
}

// backupCover is what the backup targets back up, from one look at them:
// whether there are any (Any) and whether one backs up sites.
type backupCover struct {
	Any, Sites bool
}

// backupCover looks at the backup targets once. Nothing when backups are
// not set up on this server or the targets can't be read.
func (s *Service) backupCover(ctx context.Context) backupCover {
	var c backupCover
	if s.backups.cfg.Targets == nil || s.secrets == nil {
		return c
	}
	list, err := s.store.BackupTargets(ctx)
	if err != nil {
		return c
	}
	for _, t := range list {
		p := targetParts(t)
		c.Any = true
		c.Sites = c.Sites || worker.HasPart(p, worker.PartSites)
	}
	return c
}

// offerSiteExclusion sets BackupExclusionOffered on views of sites the
// actor can see: the switch that leaves a site out of backups is offered
// when the actor may change the site (SetSiteBackupExcluded) and a target
// backs up sites, or the site is left out already (so it can be taken in
// again). One look at the targets for all of them; views without a name
// (answers with an error) stay as they are.
func (s *Service) offerSiteExclusion(ctx context.Context, a Actor, views ...*Site) {
	var c *backupCover
	for _, v := range views {
		if v == nil || v.Name == "" {
			continue
		}
		if c == nil {
			cv := s.backupCover(ctx)
			c = &cv
		}
		v.BackupExclusionOffered = needWrite(a) == nil && (c.Sites || v.BackupExcluded)
	}
}

// exclusionChange is list with name added (excluded) or taken out.
func exclusionChange(list []string, name string, excluded bool) []string {
	list = slices.DeleteFunc(list, func(n string) bool { return n == name })
	if excluded {
		list = append(list, name)
	}
	return list
}

func exclusionDetail(excluded bool) string {
	if excluded {
		return "on: left out of backups from now on"
	}
	return "off: backed up again from now on"
}

// backupExclusionGone hands the backup service the job again after a site
// that was left out of backups was deleted, so a new one of the
// same name is not left out.
func (s *Service) backupExclusionGone(ctx context.Context) {
	b := s.backups
	b.mu.Lock()
	defer b.mu.Unlock()
	s.writeBackupJobLocked(ctx)
}
