import { Button } from '@ui-sdk/react/button'
import { confirm } from '@ui-sdk/react/alert-dialog'
import { toast } from '@ui-sdk/react/toast'
import { useState } from 'react'
import { errorMessage, isSavedButNotApplied } from '../../shared/api/index.ts'
import { formatDateTime, isoTimestamp } from '../../shared/format/index.ts'
import { useMutation } from '../../shared/query/index.ts'
import { LoadingState, Section } from '../../shared/ui/index.ts'
import { getBackupVersions, restoreBackupVersion } from './api.ts'
import { backupVersionLabel, backupVersionPhrase, capitalized, versionContents } from './releases.ts'
import type { BackupVersion, BackupVersions } from './types.ts'

type BackupVersionsSectionProps = {
  site: string
  /** The site is left out of backups (as the site page knows it). */
  excluded: boolean
  onRestored: () => Promise<void>
}

type State =
  | { kind: 'idle' }
  | { kind: 'loading' }
  | { kind: 'failed'; message: string }
  | { kind: 'loaded'; data: BackupVersions }

/**
 * Versions of the site that are no longer on the server but still in a
 * backup. Looking through the backups takes a while, so it starts only
 * when asked. The site page gives it a new key when the site is left out
 * of backups or taken in again, so a list looked up before (and a look
 * still under way) is dropped.
 */
export function BackupVersionsSection({ site, excluded, onRestored }: BackupVersionsSectionProps) {
  const [state, setState] = useState<State>({ kind: 'idle' })
  const restoreVersion = useMutation({
    mutationFn: (version: BackupVersion) => restoreBackupVersion(site, version),
    meta: { errorToast: true, notAppliedWarning: true },
  })

  async function look() {
    setState({ kind: 'loading' })
    try {
      setState({ kind: 'loaded', data: await getBackupVersions(site) })
    } catch (error) {
      setState({ kind: 'failed', message: errorMessage(error) })
    }
  }

  async function restore(version: BackupVersion) {
    const phrase = backupVersionPhrase(version)
    const yes = await confirm({
      title: 'Restore this version?',
      description: `${capitalized(phrase)} is added to the versions of this site. Visitors keep seeing the live version until you make it live.`,
      confirmLabel: 'Restore',
      cancelLabel: 'Cancel',
    })
    if (!yes) return
    try {
      await restoreVersion.mutateAsync(version)
      toast.success(`${capitalized(phrase)} is back. It is not live yet.`)
    } catch (error) {
      // The toast is already shown (meta.errorToast). Saved but not applied yet: the version is back anyway.
      if (!isSavedButNotApplied(error)) return
    }
    if (state.kind === 'loaded') {
      setState({
        kind: 'loaded',
        data: { ...state.data, versions: state.data.versions.filter((v) => v.id !== version.id) },
      })
    }
    await onRestored()
  }

  const busy = state.kind === 'loading'
  return (
    <Section
      title="Older versions in backups"
      description="Versions that are no longer kept here can still be in a backup. Restoring one adds it to the versions above without making it live."
      actions={
        <Button onClick={look} disabled={busy}>
          {state.kind === 'idle' ? 'Look in backups' : 'Look again'}
        </Button>
      }
    >
      {state.kind === 'idle' ? (
        <p className="muted">
          {excluded
            ? 'This site is left out of backups, so backups made since then hold none of its versions. Older backups can still have some. '
            : ''}
          Looking through the backups can take a minute.
        </p>
      ) : state.kind === 'loading' ? (
        <LoadingState label="Looking through the backups…" />
      ) : state.kind === 'failed' ? (
        <p className="form-error" role="alert">
          {state.message}
        </p>
      ) : (
        <BackupVersionList data={state.data} onRestore={restore} />
      )}
    </Section>
  )
}

export function BackupVersionList({ data, onRestore }: { data: BackupVersions; onRestore: (v: BackupVersion) => Promise<void> }) {
  return (
    <>
      {data.problems.map((p) => (
        <p key={p.target} className="form-error" role="alert">
          Could not look in “{p.target_name}”: {p.error}
        </p>
      ))}
      {data.excluded ? (
        <p className="muted">
          This site is left out of backups, so backups made since then hold none of its versions.
          {data.versions.length > 0
            ? ' These are from before.'
            : data.problems.length === 0
              ? ' No versions from before were found either.'
              : ' No versions from before were found in the backups that could be read.'}
        </p>
      ) : null}
      {data.versions.length === 0 ? (
        data.excluded ? null : (
          <p className="muted">
            {data.problems.length === 0
              ? 'Every version in the backups is still here.'
              : 'No other versions found in the backups that could be read.'}
          </p>
        )
      ) : (
        <ul className="version-list" aria-label="Versions in backups">
          {data.versions.map((version) => {
            const label = backupVersionLabel(version)
            return (
              <li key={version.id} className="version-row">
                <div className="version-main">
                  {version.published_at ? <time dateTime={isoTimestamp(version.published_at)}>{label}</time> : <span>{label}</span>}
                  <span className="muted">
                    {versionContents(version.files, version.bytes)} · in the backup of{' '}
                    <time dateTime={isoTimestamp(version.backup_time)}>{formatDateTime(version.backup_time)}</time> on “
                    {version.target_name}”
                  </span>
                </div>
                <div className="version-actions">
                  <Button pendingAnnouncement="Restoring version" onClick={() => onRestore(version)}>
                    Restore<span className="visually-hidden"> ({backupVersionPhrase(version)})</span>
                  </Button>
                </div>
              </li>
            )
          })}
        </ul>
      )}
    </>
  )
}
