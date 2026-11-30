import type { TemplateInstallState } from './templates.ts'

/** How a site that runs as an app is checked and built. */
export type AppSettings = {
  /** Asked for to see whether a new version answers, e.g. "/". */
  health_path: string
  /** How long a new version may take to answer before going live is given up. */
  health_timeout_seconds: number
  /** How a source without its own recipe is built: "", "astro" or "nextjs". */
  preset: string
  /**
   * The Dockerfile the app is built from, as a path in the repository (built with the repository's top as its
   * context). Empty: the one in the site's folder, else the one at the top, else the preset. Older panels don't send it.
   */
  dockerfile?: string
  /** The port the app listens on; 0 or missing: the one the app declares. */
  port?: number
  /** The ready-made image the app runs instead of being built from a repository; missing when it is built. */
  image?: string
  /** "UID:GID" the app starts as, chosen by the template it was set up from; missing: the app's own choice. */
  user?: string
  /** The app's memory limit in bytes, chosen by its template; missing: the server's default. */
  memory_bytes?: number
  /** What the running app gets as its environment. Only in answers; secret values are never sent. */
  variables?: AppVariable[]
  /** The stored variables can't be read (the server's key changed): they must be entered again. */
  variables_unreadable?: boolean
}

/** A variable of a running app as shown: secret ones come without their value. */
export type AppVariable = {
  name: string
  value?: string
  secret: boolean
  // The linked database that sets it; it is changed on the database's page only.
  database?: string
}

/** The state of a version of an app. */
export type AppVersionState = {
  /** ready, switching (being made live) or failed (making it live failed). */
  state: 'ready' | 'switching' | 'failed'
  message?: string
  /** Removed to make room for newer versions: needs a new build to go live. */
  image_gone?: boolean
  recipe?: string
  /** The ready-made image the version was fetched from, and the digest the registry gave for it. */
  from?: string
  from_digest?: string
}

export type Site = {
  name: string
  owner: string
  /** "static" (files) or "app" (keeps running). Older panels don't send it. */
  kind?: 'static' | 'app'
  /** Settings of an app site. */
  app?: AppSettings
  domains: string[]
  current_release: string
  releases: string[]
  /** Kept versions, newest first. Older panels don't send it. */
  versions?: Version[]
  /** Versions can be opened on an address of their own. */
  preview_addresses?: boolean
  /**
   * Older versions can be looked for in backups: backup targets are set up
   * (also ones that no longer back up sites) and the person may change the
   * site. Only in the answer for one site.
   */
  backups?: boolean
  /** The site's files are left out of every backup. Older panels don't send it. */
  backup_excluded?: boolean
  /**
   * The switch that leaves the site out of backups applies: the person may
   * change the site and a backup target backs up sites, or it is left out
   * already. Older panels don't send it.
   */
  backup_exclusion_offered?: boolean
  /** How far setting it up from a template got, while that goes on. Only in the answer for one site. */
  install?: TemplateInstallState
}

export type Version = {
  id: string
  /**
   * "static" (files) or "app". A site keeps the versions of the kind it had
   * before; they can't be made live. Older panels don't send it.
   */
  kind?: 'static' | 'app'
  live: boolean
  /** Published without being made live, and not live since. */
  pending: boolean
  /** Opens this version, live or not; empty when versions have no address. */
  preview_url: string
  /** The pull request this version is the preview of; removed when it is closed. */
  pull_request?: number
  /** The id of the version in a backup this one was restored from. */
  restored_from?: string
  /** State of a version of an app site. */
  app?: AppVersionState
}

/** A version that a backup holds and the server does not. */
export type BackupVersion = {
  id: string
  published_at?: string
  target: string
  target_name: string
  backup: string
  backup_time: string
  files: number
  bytes: number
}

export type BackupVersions = {
  versions: BackupVersion[]
  problems: { target: string; target_name: string; error: string }[]
  /** The site is left out of backups, so backups made since hold none of its versions. */
  excluded?: boolean
}

/** The answer to publishing: the site and the new version. */
export type Publication = Site & {
  published_release: string
  published_live: boolean
  preview_url: string
}
