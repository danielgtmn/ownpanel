import { renderToStaticMarkup } from 'react-dom/server'
import { describe, expect, it, vi } from 'vitest'
import type { BackupRun } from './api.ts'
import { Notices } from './BackupsPage.tsx'
import { RecoveryKeyView } from '../../shared/backups/index.ts'
import { targetFixture } from './testing.ts'
import { RunRow, TargetCard } from './TargetCard.tsx'
import { PartsChoice } from './PartsChoice.tsx'

const noop = () => Promise.resolve()

const run: BackupRun = {
  id: 'run1',
  trigger: 'schedule',
  status: 'succeeded',
  started_at: '2026-11-28T03:00:00Z',
  finished_at: '2026-11-28T03:01:30Z',
  snapshot_id: 's1',
  files: 1200,
  bytes: 45_000_000,
  new_bytes: 2_000_000,
  uploaded: 3,
  pruned: 2,
  error: '',
}

function card(overrides: Parameters<typeof targetFixture>[0], scheduled = true) {
  return renderToStaticMarkup(
    <TargetCard
      target={targetFixture(overrides)}
      scheduled={scheduled}
      onRun={noop}
      onEdit={() => {}}
      onSchedule={() => {}}
      onTest={noop}
      onRemove={noop}
    />,
  )
}

describe('a run', () => {
  it('shows size, duration and what was cleaned up', () => {
    const html = renderToStaticMarkup(<RunRow run={run} />)
    expect(html).toContain('Backed up')
    expect(html).toContain('45 MB')
    expect(html).toContain('2.0 MB new')
    expect(html).toContain('Took 2 minutes')
    expect(html).toContain('2 old backups removed')
  })

  it('explains a failure in plain words', () => {
    const html = renderToStaticMarkup(
      <RunRow run={{ ...run, status: 'failed', error: 'the address of the target cannot be reached; check the host name or address and the port' }} />,
    )
    expect(html).toContain('Failed')
    expect(html).toContain('Nothing answered at this address')
    expect(html).not.toContain('host name or address and the port')
    expect(html).not.toContain('45 MB')
  })

  it('says when old backups could not be removed', () => {
    const html = renderToStaticMarkup(
      <RunRow run={{ ...run, error: 'the backup worked, but old backups could not be removed: there is no space left on the target' }} />,
    )
    expect(html).toContain('removing old backups did not')
    expect(html).toContain('The storage is full.')
  })
})

describe('a target', () => {
  it('can be backed up now unless one waits or runs', () => {
    expect(card({})).toMatch(/<button[^>]*>Back up now/)
    expect(card({ requested: true })).toMatch(/<button[^>]*disabled[^>]*>Back up now/)
    expect(card({ requested: true })).toContain('Waiting to start')
    expect(card({ running: { trigger: 'manual', started_at: run.started_at } })).toContain('Backing up…')
  })

  it('cannot be backed up now where nothing runs backups', () => {
    const html = card({}, false)
    expect(html).toMatch(/<button[^>]*disabled[^>]*>Back up now/)
    expect(html).toContain('Only by hand on this server')
  })

  it('shows the size of each part and what was left out by choice', () => {
    const html = renderToStaticMarkup(
      <RunRow
        run={{
          ...run,
          parts: [
            { name: 'panel', files: 3, bytes: 500_000, new_bytes: 0 },
            { name: 'sites', files: 1197, bytes: 44_500_000, new_bytes: 2_000_000 },
          ],
          excluded_sites: 2,
          excluded_mailboxes: 1,
        }}
      />,
    )
    expect(html).toContain('<dt>Panel settings</dt><dd>3 files, 500 KB, nothing new</dd>')
    expect(html).toContain('<dt>Sites</dt><dd>1,197 files, 45 MB, 2.0 MB new</dd>')
    expect(html).toContain('2 sites and 1 mailbox not backed up')
  })

  it('names the files a backup left out', () => {
    const html = renderToStaticMarkup(
      <RunRow run={{ ...run, skipped: 7, skipped_first: [{ path: 'sites/blog/releases/1/sock', reason: 'special file' }] }} />,
    )
    expect(html).toContain('7 files were left out: they couldn&#x27;t be read or aren&#x27;t ordinary files')
    expect(html).toContain('sites/blog/releases/1/sock')
    expect(html).toContain('and 6 more')
  })

  it('shows the last failure', () => {
    const html = card({ last_run: { ...run, status: 'failed', error: 'the target refused the sign-in; check the user name, password or key' } })
    expect(html).toContain('The last backup failed')
    expect(html).toContain('refused the sign-in')
  })

  it('does not repeat a failed connection test that says the same', () => {
    const unreachable = 'the address of the target cannot be reached; check the host name or address and the port'
    const failed = { ...run, status: 'failed' as const, error: unreachable }
    const same = card({ last_run: failed, checked_at: run.finished_at, check_error: unreachable })
    expect(same).not.toContain('The last connection test failed')
    const other = card({ checked_at: run.finished_at, check_error: 'the target refused the sign-in; check the user name, password or key' })
    expect(other).toContain('The last connection test failed')
  })
})

describe('what is backed up', () => {
  it('shows the panel settings as always included, with why', () => {
    const html = renderToStaticMarkup(<PartsChoice value={['panel', 'mail']} onChange={() => {}} />)
    expect(html).toContain('Panel settings')
    expect(html).toContain('Always included')
    expect(html).toContain('can be issued again')
    expect(html).toContain('href="#/sites"')
    expect(html).toContain('href="#/mail"')
  })

  it('says on the card what is backed up and when', () => {
    expect(card({ parts: ['panel', 'mail'] })).toContain('Panel settings and e-mail')
    expect(card({})).toContain('Everything')
    const html = card({})
    expect(html).toContain('Every day at 03:00')
    expect(html).toContain('Keeps one a day for 7 days')
    expect(html).toMatch(/<button[^>]*>Schedule and keeping/)
  })
})

describe('a backup under way', () => {
  const running = {
    trigger: 'manual' as const,
    started_at: '2026-11-28T03:00:00Z',
    progress: {
      part: 'mail',
      done: ['panel', 'sites'],
      files: 1500,
      bytes: 30_000_000,
      new_bytes: 2_500_000,
      uploaded: 4,
      updated_at: '2026-11-28T03:01:00Z',
    },
    expected_files: 3000,
  }

  it('shows its steps, counts and how far it is', () => {
    const html = card({ running })
    expect(html).toContain('Backing up e-mail…')
    expect(html).toMatch(/data-state="done"[^>]*>.*?Panel settings/)
    expect(html).toMatch(/data-state="running"[^>]*aria-current="step"[^>]*>.*?E-mail/)
    expect(html).toMatch(/data-state="waiting"[^>]*>.*?Certificates/)
    expect(html).toContain('1,500 files so far in this backup, 2.5 MB of it new')
    expect(html).toContain('3,000 files of the last backup')
    expect(html).toContain('aria-valuenow="50"')
  })

  it('announces only the heading, not the numbers of every look', () => {
    const html = card({ running })
    expect(html.match(/role="status"|aria-live/g)).toEqual(['role="status"'])
    expect(html).toContain('<strong role="status">Backing up e-mail…</strong>')
  })

  it('says how old the numbers are when the backup has been quiet', () => {
    vi.useFakeTimers({ now: Date.parse(running.progress.updated_at) + 4 * 60_000 })
    try {
      expect(card({ running })).toContain('Last news from the backup 4 minutes ago.')
      vi.setSystemTime(Date.parse(running.progress.updated_at) + 10_000)
      expect(card({ running })).not.toContain('Last news')
    } finally {
      vi.useRealTimers()
    }
  })

  it('gets ready before the first report, without an estimate', () => {
    const html = card({ running: { ...running, progress: null, expected_files: null } })
    expect(html).toContain('Backing up…')
    expect(html).toContain('Getting ready…')
    expect(html).not.toContain('of the last backup')
  })
})

describe('the page', () => {
  it('says when backups cannot run here', () => {
    const html = renderToStaticMarkup(
      <Notices status={{ scheduled: false, can_connect: true, recovery_key_set: false, targets: [] }} />,
    )
    expect(html).toContain('run on their own here')
  })

  it('shows the recovery key in groups', () => {
    const html = renderToStaticMarkup(<RecoveryKeyView recoveryKey="ABCDE-FGHIJ-KLMNO" />)
    expect(html.match(/<li>/g)).toHaveLength(3)
    expect(html).toContain('<li>FGHIJ</li>')
  })
})
