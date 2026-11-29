import { describe, expect, it } from 'vitest'
import type { AppData } from './appData.ts'
import { siteStatus } from './sitePage.ts'
import { isOtherKind, otherKindNote, servesFiles, toAppBlocker, toAppText, toFilesText } from './siteKind.ts'
import type { Site } from './types.ts'

const filesVersion = { id: '20261129T100000.000Z-aaaaaa', kind: 'static' as const, live: true, pending: false, preview_url: '' }
const appVersion = { id: '20261129T110000.000Z-bbbbbb', kind: 'app' as const, live: false, pending: true, preview_url: '' }

const website: Site = {
  name: 'blog',
  owner: 'root',
  kind: 'static',
  domains: ['blog.example.com'],
  current_release: filesVersion.id,
  releases: [filesVersion.id, appVersion.id],
  versions: [appVersion, filesVersion],
}
// It just became an app: the files are still live.
const becameApp: Site = { ...website, kind: 'app' }

const data = (used: number): AppData =>
  ({ state: 'ready', used_bytes: used, limit_bytes: 1e9, files: 12, files_limit: 1000, path: '/data', min_limit_bytes: 1 }) as AppData

describe('versions of the other kind', () => {
  it('tells them apart from the site', () => {
    expect(isOtherKind(website, appVersion)).toBe(true)
    expect(isOtherKind(website, filesVersion)).toBe(false)
    expect(isOtherKind(becameApp, filesVersion)).toBe(true)
    expect(isOtherKind(becameApp, appVersion)).toBe(false)
    // Older panels send no kind.
    expect(isOtherKind(website, { ...appVersion, kind: undefined })).toBe(false)
  })

  it('says why they cannot be made live', () => {
    expect(otherKindNote(website)).toContain('Change it back to an app')
    expect(otherKindNote(becameApp)).toContain('Change it back to a website')
    expect(otherKindNote(becameApp, true)).toContain('until a version of the app answers')
  })
})

describe('changing the kind', () => {
  it('names what is missing for an app', () => {
    expect(toAppBlocker(true, true)).toBeNull()
    expect(toAppBlocker(undefined, undefined)).toBeNull()
    expect(toAppBlocker(false, true)).toContain('Link a repository')
    expect(toAppBlocker(true, false)).toContain("can't run apps")
  })

  it('says the files stay online until the app answers', () => {
    expect(toAppText(website, 'main')).toBe(
      'A build of main starts. Visitors keep seeing the current files until the first version of the app answers. Uploading files is no longer possible.',
    )
    expect(toAppText({ ...website, current_release: '' }, undefined)).toContain('A build starts. The site shows content once')
  })

  it('says how much data goes', () => {
    const app: Site = { ...becameApp, current_release: appVersion.id }
    expect(toFilesText(app, data(1_400_000))).toContain('all the data it keeps (1 MB, 12 files and folders)')
    expect(toFilesText(app, data(1_400_000))).toContain('Visitors see the files that were live before, or else the newest version of files.')
    expect(toFilesText(app, null)).toContain('and all the data it keeps.')
    const noFiles: Site = { ...app, versions: [appVersion] }
    expect(toFilesText(noFiles, data(0))).toContain('no content yet')
    expect(toFilesText(noFiles, data(0))).toContain("can't be undone")
  })

  it('shows a site that became an app as live while it serves files', () => {
    expect(servesFiles(becameApp)).toBe(true)
    expect(servesFiles(website)).toBe(false)
    expect(siteStatus(becameApp)).toEqual({ label: 'Live', tone: 'positive' })
  })
})
