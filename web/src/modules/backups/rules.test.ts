import { describe, expect, it } from 'vitest'
import {
  scheduleSavedText,
  draftFromTarget,
  emptyDraft,
  explainError,
  pruneProblem,
  formatDuration,
  formatSize,
  partLabel,
  partsText,
  placeText,
  providerLabel,
  retentionProblem,
  retentionText,
  scheduleProblem,
  scheduleText,
  settingsFromDraft,
  targetState,
  isBusy,
  mayClose,
  targetChange,
  validateDraft,
} from './rules.ts'
import {
  chosenPartsText,
  excludedText,
  initialParts,
  normalParts,
  progressCounts,
  progressShare,
  progressSteps,
  runPartText,
  staleText,
} from './rules.ts'
import type { BackupProgress, BackupRun } from './api.ts'
import { recoveryKeyGroups } from '../../shared/backups/index.ts'
import { HOST_KEY, targetFixture } from './testing.ts'

describe('words', () => {
  it('says how long backups are kept', () => {
    expect(retentionText({ last: 0, daily: 7, weekly: 4, monthly: 6 })).toBe(
      'Keeps one a day for 7 days, one a week for 4 weeks and one a month for 6 months.',
    )
    expect(retentionText({ last: 1, daily: 0, weekly: 0, monthly: 0 })).toBe('Keeps the newest 1 backup.')
  })

  it('says when backups run', () => {
    expect(scheduleText({ times: ['15:30', '03:00'], alert_after_days: 3 })).toBe('Every day at 03:00 and 15:30')
    expect(scheduleText({ times: [], alert_after_days: 3 })).toBe('Only when you start one')
  })

  it('formats sizes and durations', () => {
    expect(formatSize(512)).toBe('512 bytes')
    expect(formatSize(1_500_000)).toBe('1.5 MB')
    expect(formatSize(2_340_000_000)).toBe('2.3 GB')
    expect(formatDuration('2026-11-28T03:00:00Z', '2026-11-28T03:00:42Z')).toBe('42 seconds')
    expect(formatDuration('2026-11-28T03:00:00Z', '2026-11-28T04:05:00Z')).toBe('1 hour 5 min')
  })

  it('names the parts of a backup in plain words', () => {
    expect(partsText(['ownpanel.db', 'secret.key', 'sites', 'caddy', 'mail-tls', 'mail'])).toBe(
      'Holds panel settings, sites, certificates and e-mail',
    )
    expect(partsText(['sites', 'app-data', 'databases'])).toBe('Holds sites, data of apps and databases')
  })

  it('names the data of apps and the databases in the sizes of a run', () => {
    expect(partLabel('sites')).toBe('Sites')
    expect(partLabel('app-data')).toBe('Data of apps')
    expect(partLabel('databases')).toBe('Databases')
  })

  it('describes the place without technical names', () => {
    const box = targetFixture()
    expect(providerLabel(box)).toBe('Hetzner Storage Box')
    expect(placeText(box)).toBe('u12345.your-storagebox.de, folder ownpanel')
    const s3 = targetFixture({
      type: 's3',
      settings: { type: 's3', endpoint: 'https://fsn1.your-objectstorage.com', region: 'fsn1', bucket: 'b', prefix: 'srv' },
    })
    expect(providerLabel(s3)).toBe('Cloud storage')
    expect(placeText(s3)).toBe('Bucket b/srv at fsn1.your-objectstorage.com')
  })

  it('groups the recovery key in fives', () => {
    expect(recoveryKeyGroups('abcde-FGHIJ-klm')).toEqual(['ABCDE', 'FGHIJ', 'KLM'])
  })
})

describe('errors in plain words', () => {
  it('turns the panel words into what to check', () => {
    expect(explainError('the address of the target cannot be reached; check the host name or address and the port')).toBe(
      'Nothing answered at this address. Check the server name and port, and that the storage is turned on.',
    )
    expect(explainError('the target refused the sign-in; check the user name, password or key')).toMatch(/refused the sign-in/)
    expect(explainError("the server's host key does not match the one given; check the host key")).toMatch(/identify it/)
    expect(explainError('the backups there were made with another recovery key')).toMatch(/another server/)
  })

  it('falls back to the message itself, as a sentence', () => {
    expect(explainError('the backup target could not be used; the server log has the details')).toBe(
      'The backup target could not be used; the server log has the details.',
    )
    expect(explainError('')).toBe('Something went wrong.')
  })

  it('finds why old backups could not be removed', () => {
    expect(pruneProblem('the backup worked, but old backups could not be removed: there is no space left on the target')).toBe(
      'there is no space left on the target',
    )
    expect(pruneProblem('the target did not answer in time')).toBeNull()
  })
})

describe('the setup form', () => {
  it('asks for what a server needs', () => {
    const errors = validateDraft(emptyDraft('storagebox'), null)
    expect(Object.keys(errors).sort()).toEqual(['host', 'hostKeys', 'name', 'password', 'user'])
  })

  it('keeps stored secrets when editing', () => {
    const draft = { ...draftFromTarget(targetFixture()) }
    expect(validateDraft(draft, ['password'])).toEqual({})
    expect(settingsFromDraft(draft)).toEqual({
      type: 'sftp',
      addr: 'u12345.your-storagebox.de:23',
      user: 'u12345',
      host_keys: [HOST_KEY],
      root: 'ownpanel',
    })
  })

  it('refuses a fingerprint that is not one', () => {
    const draft = { ...draftFromTarget(targetFixture()), hostKeys: 'hello' }
    expect(validateDraft(draft, ['password']).hostKeys).toMatch(/key type/)
  })

  it('builds cloud storage settings', () => {
    const draft = {
      ...emptyDraft('s3'),
      name: 'Cloud',
      endpoint: 'https://fsn1.your-objectstorage.com/',
      region: 'fsn1',
      bucket: 'my-backups',
      prefix: '/srv/',
      accessKeyId: 'AK',
      secretAccessKey: 'SK',
    }
    expect(validateDraft(draft, null)).toEqual({})
    expect(settingsFromDraft(draft)).toEqual({
      type: 's3',
      endpoint: 'https://fsn1.your-objectstorage.com',
      region: 'fsn1',
      bucket: 'my-backups',
      prefix: 'srv',
      path_style: false,
      access_key_id: 'AK',
      secret_access_key: 'SK',
    })
    expect(validateDraft({ ...draft, endpoint: 'http://example.com' }, null).endpoint).toMatch(/https/)
    expect(validateDraft({ ...draft, bucket: 'b' }, null).bucket).toMatch(/3 to 63/)
  })
})

describe('schedule and retention', () => {
  it('checks times and days', () => {
    expect(scheduleProblem(['03:00'], 3)).toBeNull()
    expect(scheduleProblem([null], 3)).toMatch(/Enter every time/)
    expect(scheduleProblem(['03:00', '03:00'], 3)).toMatch(/only be there once/)
    expect(scheduleProblem([], 400)).toMatch(/0 to 365/)
  })

  it('keeps at least one backup', () => {
    expect(retentionProblem({ last: 0, daily: 0, weekly: 0, monthly: 0 })).toMatch(/at least one/)
    expect(retentionProblem({ last: 0, daily: 7, weekly: 0, monthly: 0 })).toBeNull()
  })
})

describe('target state', () => {
  const run = {
    id: 'r',
    trigger: 'manual' as const,
    status: 'failed' as const,
    started_at: '2026-11-28T03:00:00Z',
    finished_at: '2026-11-28T03:00:05Z',
    snapshot_id: '',
    files: 0,
    bytes: 0,
    new_bytes: 0,
    uploaded: 0,
    pruned: 0,
    error: 'x',
  }
  it('shows running before failure, failure before success', () => {
    expect(targetState(targetFixture()).label).toBe('No backup yet')
    expect(targetState(targetFixture({ requested: true })).label).toBe('Waiting to start')
    // A request nobody took up is a problem, and can be asked for again.
    const stuck = targetFixture({ requested: true, request_stuck: true })
    expect(targetState(stuck)).toEqual({ tone: 'warning', label: "Didn't start" })
    expect(isBusy(stuck)).toBe(false)
    expect(isBusy(targetFixture({ requested: true }))).toBe(true)
    expect(targetState(targetFixture({ last_run: run, last_success: { ...run, status: 'succeeded' } })).label).toBe('Last backup failed')
    expect(targetState(targetFixture({ last_run: run, running: { trigger: 'manual', started_at: run.started_at } })).label).toBe('Backing up')
  })
})

describe('changing a place', () => {
  const target = targetFixture()
  const settings = settingsFromDraft(draftFromTarget(target))

  it('wants the secret of a sign-in method that has none stored', () => {
    const toKey = { ...draftFromTarget(target), auth: 'key' as const }
    expect(validateDraft(toKey, ['password']).privateKey).toBe('Paste the private key.')
    expect(validateDraft(toKey, ['private_key'])).toEqual({})
    const toPassword = { ...draftFromTarget(targetFixture({ credentials_set: ['private_key'] })), auth: 'password' as const }
    expect(toPassword.password).toBe('')
    expect(validateDraft(toPassword, ['private_key']).password).toBe('Enter the password.')
    expect(validateDraft({ ...toPassword, password: 'new' }, ['private_key'])).toEqual({})
  })

  it('sends only what changed', () => {
    const all = initialParts(target)
    expect(targetChange(target, target.name, settings, false, all)).toBeNull()
    expect(targetChange(target, 'Offsite', settings, false, all)).toEqual({ name: 'Offsite' })
    expect(targetChange(target, target.name, settings, true, all)).toEqual({ settings })
    expect(targetChange(target, 'Offsite', settings, true, all)).toEqual({ name: 'Offsite', settings })
    expect(targetChange(target, target.name, settings, false, ['mail', 'panel'])).toEqual({ parts: ['panel', 'mail'] })
    // Nothing but the panel settings is an explicit choice, never left out.
    expect(targetChange(target, target.name, settings, false, [])).toEqual({ parts: ['panel'] })
    expect(targetChange(targetFixture({ parts: ['panel'] }), target.name, settings, false, ['panel'])).toBeNull()
  })

  it('keeps parts this page does not know', () => {
    const newer = targetFixture({ parts: ['panel', 'sites', 'calendars'] })
    expect(initialParts(newer)).toEqual(['panel', 'sites'])
    expect(targetChange(newer, newer.name, settings, false, ['panel', 'sites'])).toBeNull()
    expect(targetChange(newer, newer.name, settings, false, ['panel'])).toEqual({ parts: ['panel', 'calendars'] })
    expect(targetChange(newer, newer.name, settings, false, ['panel', 'sites', 'mail'])).toEqual({
      parts: ['panel', 'sites', 'mail', 'calendars'],
    })
  })

  it('starts a new place with every part, a changed one with its own', () => {
    expect(initialParts(null)).toEqual(['panel', 'sites', 'mail', 'certificates'])
    expect(initialParts(targetFixture({ parts: [] }))).toEqual(['panel'])
  })

  it('keeps the form open while it saves', () => {
    expect(mayClose(false, true)).toBe(false)
    expect(mayClose(false, false)).toBe(true)
    expect(mayClose(true, true)).toBe(true)
  })
})

const progress: BackupProgress = {
  part: 'mail',
  done: ['panel', 'sites'],
  files: 1500,
  bytes: 30_000_000,
  new_bytes: 2_500_000,
  uploaded: 4,
  updated_at: '2026-11-28T03:01:00Z',
}

describe('parts', () => {
  it('always include the panel settings, in the usual order', () => {
    expect(normalParts([])).toEqual(['panel'])
    expect(normalParts(['certificates', 'sites'])).toEqual(['panel', 'sites', 'certificates'])
    expect(normalParts(['mail', 'unknown'])).toEqual(['panel', 'mail'])
  })

  it('are named in plain words', () => {
    expect(chosenPartsText(['panel', 'sites', 'mail', 'certificates'])).toBe('Everything')
    expect(chosenPartsText(['panel', 'mail'])).toBe('Panel settings and e-mail')
    expect(chosenPartsText(['panel'])).toBe('Panel settings')
  })
})

describe('progress', () => {
  it('shows the parts as steps', () => {
    expect(progressSteps(['panel', 'sites', 'mail', 'certificates'], progress)).toEqual([
      { part: 'panel', state: 'done' },
      { part: 'sites', state: 'done' },
      { part: 'mail', state: 'running' },
      { part: 'certificates', state: 'waiting' },
    ])
    expect(progressSteps(['panel', 'mail'], null).map((s) => s.state)).toEqual(['waiting', 'waiting'])
    // A part the target no longer backs up but the backup under way does.
    expect(progressSteps(['panel', 'mail'], { ...progress, done: ['panel'], part: 'sites' }).map((s) => s.part)).toEqual([
      'panel',
      'sites',
      'mail',
    ])
  })

  it('estimates how far it is from the last backup, never finished', () => {
    expect(progressShare(progress, 3000)).toBe(50)
    expect(progressShare({ ...progress, files: 4000 }, 3000)).toBe(99)
    expect(progressShare(progress, null)).toBeNull()
    expect(progressShare(progress, 0)).toBeNull()
    expect(progressShare(null, 3000)).toBeNull()
  })

  it('counts files and new data', () => {
    expect(progressCounts(progress)).toBe('1,500 files so far in this backup, 2.5 MB of it new')
    expect(progressCounts({ ...progress, files: 1, new_bytes: 0 })).toBe('1 file so far in this backup, nothing new yet')
  })

  it('says how old the numbers are once the backup has been quiet for a minute', () => {
    const at = Date.parse(progress.updated_at)
    expect(staleText(progress, at + 30_000)).toBeNull()
    expect(staleText(progress, at + 59_000)).toBeNull()
    expect(staleText(progress, at + 3 * 60_000)).toBe('Last news from the backup 3 minutes ago.')
    expect(staleText(progress, at + 65 * 60_000)).toBe('Last news from the backup 1 hour 5 min ago.')
    expect(staleText(null, at + 3 * 60_000)).toBeNull()
    expect(staleText({ ...progress, updated_at: '' }, at)).toBeNull()
  })
})

describe('history', () => {
  const run = { excluded_sites: 0, excluded_mailboxes: 0 } as BackupRun

  it('says how many sites and mailboxes were left out', () => {
    expect(excludedText(run)).toBeNull()
    expect(excludedText({ ...run, excluded_sites: 2, excluded_mailboxes: 1 })).toBe(
      '2 sites and 1 mailbox not backed up, as set on their pages.',
    )
    expect(excludedText({ ...run, excluded_mailboxes: 1 })).toBe('1 mailbox not backed up, as set on its page.')
    expect(excludedText({} as BackupRun)).toBeNull()
  })

  it('gives the size of a part', () => {
    expect(runPartText({ name: 'sites', files: 1200, bytes: 45_000_000, new_bytes: 0 })).toBe('1,200 files, 45 MB, nothing new')
    expect(runPartText({ name: 'mail', files: 1, bytes: 2000, new_bytes: 2000 })).toBe('1 file, 2.0 KB, 2.0 KB new')
  })
})

describe('scheduleSavedText', () => {
  const daily = { times: ['18:00', '03:00'], alert_after_days: 3 }
  const keep = { last: 0, daily: 7, weekly: 0, monthly: 0 }
  it('says what was saved for which place', () => {
    expect(scheduleSavedText('Box', { schedule: daily, retention: null })).toBe('Box is backed up every day at 03:00 and 18:00.')
    expect(scheduleSavedText('Box', { schedule: { times: [], alert_after_days: 0 }, retention: null })).toBe(
      'Box is backed up only when you start it.',
    )
    expect(scheduleSavedText('Box', { schedule: null, retention: keep })).toBe('Box now keeps one a day for 7 days.')
    expect(scheduleSavedText('Box', { schedule: daily, retention: keep })).toBe(
      'Box is backed up every day at 03:00 and 18:00, and keeps one a day for 7 days.',
    )
    expect(scheduleSavedText('Box', { schedule: null, retention: null })).toBeNull()
  })
})
