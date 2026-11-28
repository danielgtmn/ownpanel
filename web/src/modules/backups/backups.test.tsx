import { renderToStaticMarkup } from 'react-dom/server'
import { describe, expect, it } from 'vitest'
import type { BackupRun } from './api.ts'
import { Notices } from './BackupsPage.tsx'
import { RecoveryKeyView } from '../../shared/backups/index.ts'
import { targetFixture } from './testing.ts'
import { RunRow, TargetCard } from './TargetCard.tsx'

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
