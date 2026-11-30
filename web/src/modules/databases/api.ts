import { encodeSegment, request } from '../../shared/api/index.ts'
import type { Database, DatabaseBackup, DatabaseBackups, DatabaseList, NewDatabase } from './types.ts'

export const databasesKey = ['databases'] as const
export const databaseKey = (name: string) => ['databases', name] as const

export function listDatabases(signal?: AbortSignal): Promise<DatabaseList> {
  return request<DatabaseList>('/databases', { signal })
}

export function getDatabase(name: string, signal?: AbortSignal): Promise<Database> {
  return request<Database>(`/databases/${encodeSegment(name)}`, { signal })
}

export function createDatabase(db: NewDatabase): Promise<Database> {
  return request<Database>('/databases', { method: 'POST', body: db })
}

export function deleteDatabase(name: string, unlink: boolean): Promise<void> {
  const query = `delete_data=true${unlink ? '&unlink=true' : ''}`
  return request<void>(`/databases/${encodeSegment(name)}?${query}`, { method: 'DELETE' })
}

export function linkDatabase(name: string, site: string, vars: Record<string, string>): Promise<Database> {
  return request<Database>(`/databases/${encodeSegment(name)}/links`, { method: 'POST', body: { site, vars } })
}

export function unlinkDatabase(name: string, site: string): Promise<Database> {
  return request<Database>(`/databases/${encodeSegment(name)}/links/${encodeSegment(site)}`, { method: 'DELETE' })
}

export function resetDatabasePassword(name: string): Promise<Database> {
  return request<Database>(`/databases/${encodeSegment(name)}/password`, { method: 'POST' })
}

export function setDatabaseLimits(name: string, limits: { memory_mb?: number; data_mb?: number }): Promise<Database> {
  return request<Database>(`/databases/${encodeSegment(name)}/limits`, { method: 'PUT', body: limits })
}

export function getDatabaseBackups(name: string): Promise<DatabaseBackups> {
  return request<DatabaseBackups>(`/databases/${encodeSegment(name)}/backups`)
}

export function restoreDatabase(name: string, b: DatabaseBackup): Promise<Database> {
  return request<Database>(`/databases/${encodeSegment(name)}/restore`, { method: 'POST', body: { target: b.target, backup: b.backup } })
}

export function exposeDatabase(name: string, enabled: boolean, allow: string[]): Promise<Database> {
  return request<Database>(`/databases/${encodeSegment(name)}/public`, { method: 'PUT', body: { enabled, allow } })
}

// The certificate authority clients check the database against, as a file.
export const databaseCAHref = (name: string) => `/api/databases/${encodeSegment(name)}/ca.pem`

type SiteRow = { name: string; kind?: string }

// The sites that run as an app, which a database can be linked to.
export async function listAppSites(signal?: AbortSignal): Promise<string[]> {
  const sites = await request<SiteRow[]>('/sites', { signal })
  return sites.filter((s) => s.kind === 'app').map((s) => s.name)
}
