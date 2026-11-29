import { formatDataSize, type AppData } from './appData.ts'
import { isApp } from './releases.ts'
import type { Site, Version } from './types.ts'

// Changing a site between a website (files) and an app. The texts are
// pure so the confirmations and hints are tested in one place.

/** The version is of the other kind than the site: it stays listed but can't be made live. */
export function isOtherKind(site: Site, version: Version): boolean {
  return version.kind !== undefined && version.kind !== (isApp(site) ? 'app' : 'static')
}

/** Why a version of the other kind can't be made live (or, while it is live, what it does). */
export function otherKindNote(site: Site, live = false): string {
  if (live) return 'Files, shown until a version of the app answers.'
  return isApp(site)
    ? 'Files from before this site became an app. Change it back to a website to make them live.'
    : 'From when this site was an app. Change it back to an app and build again to use it.'
}

/** What the person needs before a website can become an app, or null when nothing is missing. */
export function toAppBlocker(linked: boolean | undefined, appsOffered: boolean | undefined): string | null {
  if (appsOffered === false) return "This server can't run apps."
  if (linked === false) return 'Link a repository first: an app is built from it.'
  return null
}

/** The confirmation of a website becoming an app. */
export function toAppText(site: Site, branch: string | undefined): string {
  const build = branch ? `A build of ${branch} starts.` : 'A build starts.'
  const files = site.current_release
    ? 'Visitors keep seeing the current files until the first version of the app answers.'
    : 'The site shows content once the first version of the app answers.'
  return `${build} ${files} Uploading files is no longer possible.`
}

/** The confirmation of an app becoming a website: says how much data goes. */
export function toFilesText(site: Site, data: AppData | null): string {
  const stored =
    !data || data.state === 'none' || data.state === 'new' || data.used_bytes === 0
      ? 'all the data it keeps'
      : `all the data it keeps (${formatDataSize(data.used_bytes)}, ${data.files} files and folders)`
  const files = (site.versions ?? []).some((v) => v.kind === 'static' && !v.pull_request)
    ? 'Visitors see the files that were live before, or else the newest version of files.'
    : "Visitors see a page saying there's no content yet, until you upload files."
  return `The app stops and is deleted with its settings, variables and ${stored}. ${files} This can't be undone.`
}

/** A site that became an app serves its files until the app's first version answers. */
export function servesFiles(site: Site): boolean {
  if (!isApp(site) || !site.current_release) return false
  return (site.versions ?? []).some((v) => v.live && v.kind === 'static')
}
