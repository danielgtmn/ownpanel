import { request } from '../../shared/api/index.ts'

/** The data an app keeps (its /data folder), as the panel reports it. */
export type AppData = {
  /** "ready", "new" (no version ran yet), "none" (not known yet) or "restoring". */
  state: string
  used_bytes: number
  limit_bytes: number
  files: number
  files_limit: number
  message?: string
  /** Where the app finds its data. */
  path: string
  can_set_limit: boolean
  max_limit_bytes?: number
  min_limit_bytes: number
  can_restore: boolean
}

/** A backup that holds the app's data. */
export type AppDataBackup = {
  target: string
  target_name: string
  backup: string
  backup_time: string
  files: number
  bytes: number
}

export type AppDataBackups = {
  backups: AppDataBackup[]
  problems: { target: string; target_name: string; error: string }[]
  excluded: boolean
}

const dataPath = (site: string) => `/sites/${encodeURIComponent(site)}/app/data`

/** The query key of an app's data. */
export const appDataKey = (site: string) => ['sites', site, 'app', 'data'] as const

export function getAppData(site: string, signal?: AbortSignal): Promise<AppData> {
  return request<AppData>(dataPath(site), { signal })
}

export function setAppDataLimit(site: string, bytes: number): Promise<AppData> {
  return request<AppData>(dataPath(site), { method: 'PUT', body: { limit_bytes: bytes } })
}

export function getAppDataBackups(site: string): Promise<AppDataBackups> {
  return request<AppDataBackups>(`${dataPath(site)}/backups`)
}

export function restoreAppData(site: string, backup: AppDataBackup): Promise<AppData> {
  return request<AppData>(`${dataPath(site)}/restore`, {
    method: 'POST',
    body: { target: backup.target, backup: backup.backup },
  })
}

const MB = 1 << 20
const GB = 1 << 30

/** A size of data: "0 MB", "12 MB", "1.5 GB" (1 MB is 1024 × 1024 bytes, as limits are set). */
export function formatDataSize(bytes: number): string {
  if (bytes >= GB) {
    const value = bytes / GB
    return `${Number.isInteger(value) || value >= 10 ? Math.round(value) : value.toFixed(1)} GB`
  }
  if (bytes > 0 && bytes < MB) return 'less than 1 MB'
  return `${Math.round(bytes / MB)} MB`
}

/** "12 MB of 1 GB used". */
export function dataUsedText(data: AppData): string {
  return `${formatDataSize(data.used_bytes)} of ${formatDataSize(data.limit_bytes)} used`
}

/** A limit typed in MB; a message when it isn't one the panel takes. */
export function parseLimitMB(text: string, data: AppData): { bytes: number } | { error: string } {
  const value = Number(text.trim())
  if (!text.trim() || !Number.isInteger(value) || value <= 0) return { error: 'Enter a whole number of MB.' }
  const bytes = value * MB
  if (bytes < data.min_limit_bytes) return { error: `The app may keep at least ${data.min_limit_bytes / MB} MB.` }
  if (bytes < data.used_bytes) return { error: `The app keeps ${formatDataSize(data.used_bytes)} already; the limit can't be lower.` }
  if (data.max_limit_bytes && bytes > data.max_limit_bytes) {
    return { error: `There is room for at most ${Math.floor(data.max_limit_bytes / MB)} MB.` }
  }
  return { bytes }
}

/** What deleting the site deletes of the app's data, for the confirmation. */
export function deleteDataText(data: AppData | null): string {
  if (!data || data.state === 'none' || data.state === 'new' || data.used_bytes === 0) {
    return 'The app and all its versions and stored data are deleted.'
  }
  return `The app and all its versions are deleted, with all the data it keeps (${formatDataSize(data.used_bytes)}, ${data.files} files and folders).`
}
