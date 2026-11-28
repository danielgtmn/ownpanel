import { formatDateTime, formatReleaseDate, parseReleaseDate } from '../../shared/format/index.ts'
import type { BackupVersion, Site, Version } from './types.ts'

export { formatReleaseDate, parseReleaseDate }

export function releaseTimestamp(id: string): string | undefined {
  return parseReleaseDate(id)?.toISOString()
}

export function newestFirst(releases: string[]): string[] {
  return [...releases].reverse()
}

/** The site's versions, newest first, also from a panel that only lists ids. */
export function siteVersions(site: Site): Version[] {
  if (site.versions) return site.versions
  return newestFirst(site.releases).map((id) => ({ id, live: id === site.current_release, pending: false, preview_url: '' }))
}

/** What a version is for visitors right now. */
export function versionState(version: Version): { text: string; tone: 'positive' | 'neutral' | 'warning' } {
  if (version.live) return { text: 'Live', tone: 'positive' }
  if (version.pull_request) return { text: `Preview of pull request #${version.pull_request}`, tone: 'neutral' }
  if (version.pending) return { text: 'Not live yet', tone: 'warning' }
  return { text: 'Not live', tone: 'neutral' }
}

export function hasContent(site: Site): boolean {
  return site.current_release !== ''
}

/** A size for people: "820 bytes", "1.4 MB". */
export function formatSize(bytes: number): string {
  if (bytes < 1000) return `${bytes} ${bytes === 1 ? 'byte' : 'bytes'}`
  const units = ['KB', 'MB', 'GB', 'TB']
  let value = bytes / 1000
  let unit = 0
  while (value >= 1000 && unit < units.length - 1) {
    value /= 1000
    unit++
  }
  return `${value < 10 ? value.toFixed(1) : Math.round(value)} ${units[unit]}`
}

/** "12 files, 1.4 MB" */
export function versionContents(files: number, bytes: number): string {
  return `${files} ${files === 1 ? 'file' : 'files'}, ${formatSize(bytes)}`
}

/** When a version in a backup was published, for people. */
export function backupVersionLabel(version: BackupVersion): string {
  return version.published_at ? formatDateTime(version.published_at) : 'Unknown date'
}

/**
 * A version in a sentence: "the version from 1 Oct 2026, 12:00", or
 * "a version without a known date" when its id does not tell.
 */
export function releasePhrase(id: string): string {
  return parseReleaseDate(id) ? `the version from ${formatReleaseDate(id)}` : 'a version without a known date'
}

/** A version in a backup in a sentence, like releasePhrase. */
export function backupVersionPhrase(version: BackupVersion): string {
  return version.published_at ? `the version from ${formatDateTime(version.published_at)}` : 'a version without a known date'
}

/** The phrase at the start of a sentence. */
export function capitalized(phrase: string): string {
  return phrase.charAt(0).toUpperCase() + phrase.slice(1)
}
