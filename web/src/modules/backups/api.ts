import { encodeSegment, request } from '../../shared/api/index.ts'

export type TargetType = 's3' | 'sftp'

// What is sent to set a target up or change it. Secrets left empty when
// changing keep the stored ones; they are never sent back.
export type TargetSettings = {
  type: TargetType
  endpoint?: string
  region?: string
  bucket?: string
  prefix?: string
  path_style?: boolean
  access_key_id?: string
  secret_access_key?: string
  addr?: string
  user?: string
  password?: string
  private_key?: string
  private_key_passphrase?: string
  host_keys?: string[]
  root?: string
}

export type Schedule = {
  /** Daily times in the server's time zone, "03:00"; empty: only when asked. */
  times: string[]
  /** Mail the admins after this many days without a backup that worked; 0: never. */
  alert_after_days: number
}

export type Retention = { last: number; daily: number; weekly: number; monthly: number }

/** What a target backs up. `panel` is always included and listed first. */
export type BackupPart = 'panel' | 'sites' | 'mail' | 'certificates'

export const ALL_PARTS: readonly BackupPart[] = ['panel', 'sites', 'mail', 'certificates']

export type BackupRunPart = { name: string; files: number; bytes: number; new_bytes: number }

/** How far the backup under way is. The counts are over all parts so far. */
export type BackupProgress = {
  part: string
  done: string[] | null
  files: number
  bytes: number
  new_bytes: number
  uploaded: number
  updated_at: string
}

export type BackupRunning = {
  trigger: 'schedule' | 'manual'
  started_at: string
  /** Null right after the start, until the server first reports it. */
  progress?: BackupProgress | null
  /** Files of the last backup that worked, or null. */
  expected_files?: number | null
}

export type BackupRun = {
  id: string
  trigger: 'schedule' | 'manual'
  status: 'succeeded' | 'failed'
  started_at: string
  finished_at: string
  snapshot_id: string
  files: number
  bytes: number
  new_bytes: number
  uploaded: number
  pruned: number
  error: string
  skipped?: number
  skipped_first?: { path: string; reason: string }[] | null
  /** Sizes of the parts it backed up; empty for failed runs and older ones. */
  parts?: BackupRunPart[] | null
  excluded_sites?: number
  excluded_mailboxes?: number
}

export type BackupTarget = {
  id: string
  name: string
  type: TargetType | 'local'
  description: string
  settings: TargetSettings
  credentials_set: string[] | null
  repository_id: string
  schedule: Schedule
  retention: Retention
  /** Known parts, plus any a newer server knows and this page doesn't: those are kept as they are. */
  parts: string[]
  next_run: string | null
  last_run: BackupRun | null
  last_success: BackupRun | null
  overdue: boolean
  running: BackupRunning | null
  requested: boolean
  /** "Back up now" waited more than 15 minutes while no backup ran; asking again replaces it. */
  request_stuck?: boolean
  checked_at: string | null
  check_error: string
  created_at: string
  updated_at: string
}

export type BackupStatus = {
  scheduled: boolean
  can_connect: boolean
  recovery_key_set: boolean
  /** Nobody confirmed yet that the recovery key is kept safe: it can be fetched again. */
  recovery_key_unconfirmed?: boolean
  targets: BackupTarget[]
}

export type TestResult = { ok: boolean; state?: 'empty' | 'ours' | 'other'; error?: string }

export type Snapshot = {
  id: string
  time: string
  host: string
  parts: string[] | null
  files: number
  bytes: number
  error?: string
}

function targetPath(id: string): string {
  return `/backups/targets/${encodeSegment(id)}`
}

export async function getBackups(): Promise<BackupStatus> {
  const status = await request<BackupStatus>('/backups')
  return {
    ...status,
    targets: (status.targets ?? []).map((target) => ({
      ...target,
      schedule: { ...target.schedule, times: target.schedule?.times ?? [] },
      // Missing: an older server, which backs up everything. Empty: the panel settings only.
      parts: target.parts ?? [...ALL_PARTS],
    })),
  }
}

export function testSettings(settings: TargetSettings): Promise<TestResult> {
  return request<TestResult>('/backups/test', { method: 'POST', body: settings })
}

export function addTarget(input: {
  name: string
  settings: TargetSettings
  schedule?: Schedule
  retention?: Retention
  /** Always the explicit list: a missing list would mean every part. */
  parts: BackupPart[]
}): Promise<{ target: BackupTarget; recovery_key?: string }> {
  return request('/backups/targets', { method: 'POST', body: input })
}

export function updateTarget(id: string, change: { name?: string; settings?: TargetSettings; parts?: string[] }): Promise<BackupTarget> {
  return request<BackupTarget>(targetPath(id), { method: 'PATCH', body: change })
}

export function removeTarget(id: string): Promise<void> {
  return request<void>(targetPath(id), { method: 'DELETE' })
}

export function testTarget(id: string): Promise<TestResult> {
  return request<TestResult>(`${targetPath(id)}/test`, { method: 'POST' })
}

export function setSchedule(id: string, schedule: Schedule): Promise<BackupTarget> {
  return request<BackupTarget>(`${targetPath(id)}/schedule`, { method: 'PUT', body: schedule })
}

export function setRetention(id: string, retention: Retention): Promise<BackupTarget> {
  return request<BackupTarget>(`${targetPath(id)}/retention`, { method: 'PUT', body: retention })
}

export function runNow(id: string): Promise<BackupTarget> {
  return request<BackupTarget>(`${targetPath(id)}/run`, { method: 'POST' })
}

export async function listRuns(id: string, limit = 20): Promise<BackupRun[]> {
  const result = await request<{ runs: BackupRun[] | null }>(`${targetPath(id)}/runs?limit=${limit}`)
  return result.runs ?? []
}

export async function listSnapshots(id: string): Promise<Snapshot[]> {
  const result = await request<{ snapshots: Snapshot[] | null }>(`${targetPath(id)}/snapshots`)
  return result.snapshots ?? []
}
