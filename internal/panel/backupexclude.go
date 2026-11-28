package panel

import (
	"context"
)

// Sites and mailboxes left out of every backup (#179). Whoever may change
// a site's settings may leave it out (its owner, admins; not a read-only
// token, nor a token limited to other sites); whoever may manage a mailbox
// may leave it out. What is left out goes to the backup service with the
// job (worker.Job.ExcludeSites, ExcludeMailboxes): a site's files
// (sites/<name>/), a mailbox's messages, calendars and contacts (by its
// storage id). Backups made before stay as they are.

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

// SetMailboxBackupExcluded sets whether a mailbox's mail, calendars and
// contacts are left out of every backup, and returns the mailbox.
func (s *Service) SetMailboxBackupExcluded(ctx context.Context, a Actor, id string, excluded bool) (Mailbox, error) {
	m, err := s.visibleMailbox(ctx, a, id)
	if err != nil {
		return Mailbox{}, err
	}
	if err := needMailWrite(a); err != nil {
		return Mailbox{}, err
	}
	if m.BackupExcluded != excluded {
		b := s.backups
		b.mu.Lock()
		if err := s.store.SetMailboxBackupExcluded(ctx, m.ID, excluded); err != nil {
			b.mu.Unlock()
			return Mailbox{}, storeError(err)
		}
		s.writeBackupJobLocked(ctx)
		b.mu.Unlock()
		s.record(ctx, a, "mailbox.backup_excluded", m.LocalPart+"@"+m.Domain, exclusionDetail(excluded))
		m.BackupExcluded = excluded
	}
	return s.mailboxWithSharing(ctx, m, s.mailUsage(ctx))
}

func exclusionDetail(excluded bool) string {
	if excluded {
		return "on: left out of backups from now on"
	}
	return "off: backed up again from now on"
}

// backupExclusionGone hands the backup service the job again after a site
// or mailbox that was left out of backups was deleted, so a new one of the
// same name is not left out.
func (s *Service) backupExclusionGone(ctx context.Context) {
	b := s.backups
	b.mu.Lock()
	defer b.mu.Unlock()
	s.writeBackupJobLocked(ctx)
}
