import type { BackupTarget } from './api.ts'

export const HOST_KEY = '[u12345.your-storagebox.de]:23 ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAIICf9svRenC'

export function targetFixture(overrides: Partial<BackupTarget> = {}): BackupTarget {
  return {
    id: 't1',
    name: 'Storage Box',
    type: 'sftp',
    description: '',
    settings: { type: 'sftp', addr: 'u12345.your-storagebox.de:23', user: 'u12345', host_keys: [HOST_KEY], root: 'ownpanel' },
    credentials_set: ['password'],
    repository_id: 'r1',
    schedule: { times: ['03:00'], alert_after_days: 3 },
    retention: { last: 0, daily: 7, weekly: 4, monthly: 6 },
    parts: ['panel', 'sites', 'mail', 'certificates'],
    next_run: null,
    last_run: null,
    last_success: null,
    overdue: false,
    running: null,
    requested: false,
    checked_at: null,
    check_error: '',
    created_at: '2026-11-28T10:00:00Z',
    updated_at: '2026-11-28T10:00:00Z',
    ...overrides,
  }
}
