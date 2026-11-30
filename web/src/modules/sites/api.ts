import { request } from '../../shared/api/index.ts'
import type { BuildVariableInput } from './builds.ts'
import type { Run } from './source.ts'
import type { AppSettings, BackupVersion, BackupVersions, Publication, Site } from './types.ts'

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

/** Creates a site that runs as an app. */
export function createAppSite(name: string, domains: string[], app: AppSettings): Promise<Site> {
  return request<Site>(sitePath(name), { method: 'PUT', body: { domains, kind: 'app', app } })
}

/** Sets the ready-made image an app runs and fetches it; "" builds it from a repository again. */
export function setSiteImage(name: string, image: string): Promise<Site> {
  return request<Site>(`${sitePath(name)}/image`, { method: 'PUT', body: { image } })
}

export function saveAppSettings(name: string, app: Omit<AppSettings, 'variables'>): Promise<Site> {
  return request<Site>(`${sitePath(name)}/app/settings`, { method: 'PUT', body: app })
}

/** Replaces what a running app gets as its environment; a variable without a value keeps the one it has. */
export function saveAppVariables(name: string, variables: BuildVariableInput[]): Promise<Site> {
  return request<Site>(`${sitePath(name)}/app/variables`, { method: 'PUT', body: { variables } })
}

/** Whether sites that run as an app can be created on this server. */
export async function appsOffered(): Promise<boolean> {
  const answer = await request<{ offered: boolean }>('/apps/offered')
  return answer.offered
}

// databases: databases linked only to this site that go with it, with their data.
export function deleteSite(name: string, databases: string[] = []): Promise<void> {
  const query = databases.length ? `?delete_data=true&${databases.map((d) => `database=${encodeURIComponent(d)}`).join('&')}` : ''
  return request<void>(`${sitePath(name)}${query}`, { method: 'DELETE' })
}

// A database linked to a site. only: no other site uses it; can_delete: it can go with the site.
export type SiteDatabase = { name: string; engine_label: string; only: boolean; can_delete: boolean }

export async function getSiteDatabases(name: string): Promise<SiteDatabase[]> {
  const answer = await request<{ databases: SiteDatabase[] }>(`${sitePath(name)}/databases`)
  return answer.databases
}

export function publishArchive(name: string, file: Blob, live = true): Promise<Publication> {
  const query = live ? '' : '?live=false'
  return request<Publication>(`${sitePath(name)}/deployments${query}`, { method: 'POST', rawBody: file })
}

export function makeLive(name: string, release: string): Promise<Site> {
  return request<Site>(`${sitePath(name)}/rollback`, { method: 'POST', body: { release } })
}

/** The site after its kind changed; for a new app, the build that started or why none did. */
export type SiteKindChange = {
  site: Site
  build?: Run
  build_error?: string
}

/**
 * Changes a site between files and app. Back to files deletes the app's
 * data, so it is sent only after the person agreed to that.
 */
export function changeSiteKind(name: string, kind: 'static' | 'app'): Promise<SiteKindChange> {
  return request<SiteKindChange>(`${sitePath(name)}/kind`, {
    method: 'PUT',
    body: kind === 'app' ? { kind } : { kind, delete_data: true },
  })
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
