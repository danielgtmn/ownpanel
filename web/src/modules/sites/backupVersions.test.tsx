import { renderToStaticMarkup } from 'react-dom/server'
import { beforeEach, describe, expect, it, vi } from 'vitest'
import { withQuery } from '../../shared/query/testing.tsx'
import { setSiteBackupExcluded } from './api.ts'
import { BackupExclusionSection } from './BackupExclusionSection.tsx'
import { changeSiteBackup, showsSiteBackupSwitch } from './backupExclusion.ts'
import { BackupVersionList } from './BackupVersionsSection.tsx'
import { backupVersionLabel, backupVersionPhrase, capitalized, formatSize, releasePhrase, versionContents } from './releases.ts'
import type { BackupVersion } from './types.ts'

const ui = vi.hoisted(() => ({
  confirm: vi.fn<(options: { title: string; description: string; confirmLabel: string }) => Promise<boolean>>(),
  toast: { success: vi.fn(), error: vi.fn(), warning: vi.fn() },
  request: vi.fn(),
}))
vi.mock('@ui-sdk/react/alert-dialog', () => ({ confirm: ui.confirm }))
vi.mock('@ui-sdk/react/toast', () => ({ toast: ui.toast }))
vi.mock('../../shared/api/index.ts', async (original) => ({
  ...(await original<typeof import('../../shared/api/index.ts')>()),
  request: ui.request,
}))

const version: BackupVersion = {
  id: '20261001T120000.000Z-abcdef',
  published_at: '2026-10-01T12:00:00Z',
  target: 't1',
  target_name: 'Storage box',
  backup: '20261128T030000Z-0123456789abcdef',
  backup_time: '2026-11-28T03:00:00Z',
  files: 12,
  bytes: 1_400_000,
}

const restore = async () => undefined

describe('versions in backups', () => {
  it('says how large a version is', () => {
    expect(formatSize(1)).toBe('1 byte')
    expect(formatSize(820)).toBe('820 bytes')
    expect(formatSize(1_400_000)).toBe('1.4 MB')
    expect(formatSize(25_000)).toBe('25 KB')
    expect(versionContents(1, 3)).toBe('1 file, 3 bytes')
    expect(versionContents(12, 1_400_000)).toBe('12 files, 1.4 MB')
  })

  it('names a version by when it was published', () => {
    expect(backupVersionLabel(version)).not.toBe('Unknown date')
    expect(backupVersionLabel({ ...version, published_at: undefined })).toBe('Unknown date')
  })

  it('words a version without a date as such in sentences', () => {
    expect(backupVersionPhrase(version)).toMatch(/^the version from /)
    expect(capitalized(backupVersionPhrase({ ...version, published_at: undefined }))).toBe('A version without a known date')
    expect(releasePhrase('20261001T120000.000Z-abcdef')).toMatch(/^the version from /)
    expect(releasePhrase('handmade')).toBe('a version without a known date')
    const html = renderToStaticMarkup(<BackupVersionList data={{ versions: [{ ...version, published_at: undefined }], problems: [] }} onRestore={restore} />)
    expect(html).toContain('(a version without a known date)')
    expect(html).not.toContain('from Unknown date')
  })

  it('lists each version with where it is and a way to restore it', () => {
    const html = renderToStaticMarkup(<BackupVersionList data={{ versions: [version], problems: [] }} onRestore={restore} />)
    expect(html).toContain('aria-label="Versions in backups"')
    expect(html).toContain('12 files, 1.4 MB')
    expect(html).toContain('Storage box')
    expect(html).toContain('dateTime="2026-10-01T12:00:00.000Z"')
    expect(html).toContain('Restore')
  })

  it('reports targets that could not be read, and when nothing is missing', () => {
    let html = renderToStaticMarkup(<BackupVersionList data={{ versions: [], problems: [] }} onRestore={restore} />)
    expect(html).toContain('Every version in the backups is still here.')
    html = renderToStaticMarkup(
      <BackupVersionList
        data={{ versions: [], problems: [{ target: 't1', target_name: 'Storage box', error: 'the target did not answer in time' }] }}
        onRestore={restore}
      />,
    )
    expect(html).toContain('Could not look in “Storage box”: the target did not answer in time')
    expect(html).not.toContain('Every version')
  })

  it('says plainly when the site is left out of backups', () => {
    let html = renderToStaticMarkup(<BackupVersionList data={{ versions: [], problems: [], excluded: true }} onRestore={restore} />)
    expect(html).toContain('This site is left out of backups')
    expect(html).toContain('No versions from before were found either.')
    expect(html).not.toContain('Every version')
    html = renderToStaticMarkup(<BackupVersionList data={{ versions: [version], problems: [], excluded: true }} onRestore={restore} />)
    expect(html).toContain('These are from before.')
    expect(html).toContain('aria-label="Versions in backups"')
  })

  it('says only the backups that could be read were looked through', () => {
    const problems = [{ target: 't1', target_name: 'Storage box', error: 'the target did not answer in time' }]
    const html = renderToStaticMarkup(<BackupVersionList data={{ versions: [], problems, excluded: true }} onRestore={restore} />)
    expect(html).toContain('No versions from before were found in the backups that could be read.')
    expect(html).not.toContain('found either')
  })
})

describe('leaving a site out of backups', () => {
  const site = { name: 'blog', owner: 'anna', domains: [], current_release: '', releases: [], backups: true }
  const done = async () => undefined

  it('shows the switch where the panel offers it, not wherever backups can be looked in', () => {
    expect(showsSiteBackupSwitch({ ...site, backup_exclusion_offered: true })).toBe(true)
    // A target that no longer backs up sites: versions can be looked for, but leaving out would change nothing.
    expect(showsSiteBackupSwitch({ ...site, backups: true, backup_exclusion_offered: false })).toBe(false)
    expect(showsSiteBackupSwitch({ ...site })).toBe(false)
  })

  it('says what leaving out means, and shows the state', () => {
    let html = renderToStaticMarkup(withQuery(<BackupExclusionSection site={{ ...site, backup_excluded: false }} onChanged={done} />))
    expect(html).toContain('Leave out of backups')
    expect(html).toContain('can’t be brought back from there')
    expect(html).toContain('aria-checked="false"')
    html = renderToStaticMarkup(withQuery(<BackupExclusionSection site={{ ...site, backup_excluded: true }} onChanged={done} />))
    expect(html).toContain('aria-checked="true"')
  })
})

describe('switching a site out of backups and back', () => {
  const reload = vi.fn(async () => undefined)
  const save = (excluded: boolean) => setSiteBackupExcluded('blog', excluded)
  beforeEach(() => {
    vi.clearAllMocks()
    ui.confirm.mockResolvedValue(true)
    ui.request.mockResolvedValue({})
  })

  it('asks before leaving it out, then saves and reloads', async () => {
    expect(await changeSiteBackup('blog', true, save, reload)).toBe(true)
    const asked = ui.confirm.mock.calls[0][0]
    expect(asked.title).toBe('Leave blog out of backups?')
    expect(asked.description).toContain("Its versions won't be in backups made from now on")
    expect(asked.description).toContain('Backups made before keep what they hold.')
    expect(asked.confirmLabel).toBe('Leave out')
    expect(ui.request).toHaveBeenCalledWith('/sites/blog/backup', { method: 'PUT', body: { excluded: true } })
    expect(ui.toast.success).toHaveBeenCalledWith('blog is left out of backups from now on.')
    expect(reload).toHaveBeenCalledOnce()
  })

  it('changes nothing when the person cancels', async () => {
    ui.confirm.mockResolvedValue(false)
    expect(await changeSiteBackup('blog', true, save, reload)).toBe(false)
    expect(ui.request).not.toHaveBeenCalled()
    expect(reload).not.toHaveBeenCalled()
  })

  it('takes it in again at once, without asking', async () => {
    await changeSiteBackup('blog', false, save, reload)
    expect(ui.confirm).not.toHaveBeenCalled()
    expect(ui.request).toHaveBeenCalledWith('/sites/blog/backup', { method: 'PUT', body: { excluded: false } })
    expect(reload).toHaveBeenCalledOnce()
  })
})
