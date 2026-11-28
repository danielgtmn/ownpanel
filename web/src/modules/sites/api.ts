import { request } from '../../shared/api/index.ts'
import type { BackupVersion, BackupVersions, Publication, Site } from './types.ts'

const sitePath = (name: string) => `/sites/${encodeURIComponent(name)}`

export function listSites(): Promise<Site[]> {
  return request<Site[]>('/sites')
}

export function getSite(name: string): Promise<Site> {
  return request<Site>(sitePath(name))
}

export function saveSite(name: string, domains: string[]): Promise<Site> {
  return request<Site>(sitePath(name), { method: 'PUT', body: { domains } })
}

export function deleteSite(name: string): Promise<void> {
  return request<void>(sitePath(name), { method: 'DELETE' })
}

export function publishArchive(name: string, file: Blob, live = true): Promise<Publication> {
  const query = live ? '' : '?live=false'
  return request<Publication>(`${sitePath(name)}/deployments${query}`, { method: 'POST', rawBody: file })
}

export function makeLive(name: string, release: string): Promise<Site> {
  return request<Site>(`${sitePath(name)}/rollback`, { method: 'POST', body: { release } })
}

/** Leaves the site's files out of every backup, or takes them in again. */
export function setSiteBackupExcluded(name: string, excluded: boolean): Promise<Site> {
  return request<Site>(`${sitePath(name)}/backup`, { method: 'PUT', body: { excluded } })
}

export function getBackupVersions(name: string): Promise<BackupVersions> {
  return request<BackupVersions>(`${sitePath(name)}/backup-versions`)
}

export function restoreBackupVersion(name: string, version: BackupVersion): Promise<Publication> {
  return request<Publication>(`${sitePath(name)}/backup-versions/restore`, {
    method: 'POST',
    body: { target: version.target, backup: version.backup, version: version.id },
  })
}
