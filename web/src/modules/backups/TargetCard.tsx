import { Button } from '@ui-sdk/react/button'
import { Collapsible, CollapsiblePanel, CollapsibleTrigger } from '@ui-sdk/react/collapsible'
import { Progress as Bar, ProgressIndicator, ProgressLabel, ProgressTrack, ProgressValue } from '@ui-sdk/react/progress'
import { useEffect, useState } from 'react'
import { errorMessage } from '../../shared/api/index.ts'
import { formatDateTime, isoTimestamp } from '../../shared/format/index.ts'
import { StatusBadge } from '../../shared/ui/index.ts'
import { listRuns, listSnapshots, type BackupRun, type BackupTarget, type Snapshot } from './api.ts'
import {
  chosenPartsText,
  excludedText,
  explainError,
  formatDuration,
  formatSize,
  isBusy,
  partLabel,
  partsText,
  progressCounts,
  progressShare,
  progressSteps,
  runPartText,
  placeText,
  providerLabel,
  retentionText,
  pruneProblem,
  runSummary,
  scheduleText,
  skippedText,
  staleText,
  targetState,
  type StepState,
} from './rules.ts'

function When({ value }: { value: string }) {
  return <time dateTime={isoTimestamp(value)}>{formatDateTime(value)}</time>
}

const STEP_WORDS: Record<StepState, string> = { done: 'Done', running: 'Now', waiting: 'Waiting' }

function Steps({ target }: { target: BackupTarget }) {
  const steps = progressSteps(target.parts, target.running?.progress)
  return (
    <ol className="backup-steps" aria-label="Parts of this backup">
      {steps.map((step) => (
        <li key={step.part} data-state={step.state} aria-current={step.state === 'running' ? 'step' : undefined}>
          <span className="backup-step-mark" aria-hidden="true" />
          <span>{partLabel(step.part)}</span>
          <span className="muted backup-step-state">{STEP_WORDS[step.state]}</span>
        </li>
      ))}
    </ol>
  )
}

// The time now, again every 15 seconds, so "last news … ago" keeps up even
// when the numbers stop changing.
function useNow(): number {
  const [now, setNow] = useState(() => Date.now())
  useEffect(() => {
    const timer = window.setInterval(() => setNow(Date.now()), 15_000)
    return () => window.clearInterval(timer)
  }, [])
  return now
}

function Running({ target, running }: { target: BackupTarget; running: NonNullable<BackupTarget['running']> }) {
  const now = useNow()
  const { progress, expected_files: expected } = running
  const share = progressShare(progress, expected)
  const stale = staleText(progress, now)
  // Only the heading is announced: it changes once per part. The steps,
  // counts and bar change with every look and would be read out each time.
  return (
    <div className="backup-progress">
      <span className="spinner" aria-hidden="true" />
      <div className="backup-progress-body">
        <div className="choice-text">
          <strong role="status">{progress ? `Backing up ${partLabel(progress.part).toLowerCase()}…` : 'Backing up…'}</strong>
          <span className="muted">
            Started <When value={running.started_at} />. Only new and changed files are sent, so this is usually
            quick after the first time.
          </span>
        </div>
        <Steps target={target} />
        {progress ? (
          <p className="backup-progress-counts">{progressCounts(progress)}</p>
        ) : (
          <p className="muted backup-progress-counts">Getting ready…</p>
        )}
        {stale ? <p className="muted backup-fine">{stale}</p> : null}
        {share !== null && expected ? (
          <Bar value={share} className="backup-progress-bar">
            <ProgressLabel>About how far, compared with the {expected.toLocaleString()} files of the last backup</ProgressLabel>
            <ProgressValue />
            <ProgressTrack>
              <ProgressIndicator />
            </ProgressTrack>
          </Bar>
        ) : null}
      </div>
    </div>
  )
}

export function Progress({ target }: { target: BackupTarget }) {
  if (target.running) return <Running target={target} running={target.running} />
  if (target.requested && target.request_stuck) {
    return (
      <div className="backup-alert" role="status">
        <strong>The backup you asked for hasn't started.</strong>
        <p className="backup-error-summary">
          It has been waiting for more than 15 minutes, so the server's backup service may not be running. Choose
          “Back up now” to ask again. If it still doesn't start, the server needs a look.
        </p>
      </div>
    )
  }
  if (target.requested) {
    return (
      <div className="backup-progress" role="status" aria-live="polite">
        <span className="spinner" aria-hidden="true" />
        <div className="choice-text">
          <strong>Waiting to start…</strong>
          <span className="muted">The backup starts in a few seconds.</span>
        </div>
      </div>
    )
  }
  return null
}

export function ErrorText({ error }: { error: string }) {
  return <p className="backup-error-summary">{explainError(error)}</p>
}

function Skipped({ run }: { run: BackupRun }) {
  const text = skippedText(run)
  if (!text) return null
  const first = run.skipped_first ?? []
  return (
    <div className="backup-skipped">
      <p className="muted">{text}</p>
      {first.length > 0 ? (
        <ul className="backup-skipped-list">
          {first.map((file) => (
            <li key={file.path}>
              <code>{file.path}</code> <span className="muted">({file.reason})</span>
            </li>
          ))}
          {(run.skipped ?? 0) > first.length ? <li className="muted">and {((run.skipped ?? 0) - first.length).toLocaleString()} more</li> : null}
        </ul>
      ) : null}
    </div>
  )
}

function RunParts({ run }: { run: BackupRun }) {
  const parts = run.parts ?? []
  if (parts.length === 0) return null
  return (
    <dl className="backup-run-parts">
      {parts.map((part) => (
        <div key={part.name}>
          <dt>{partLabel(part.name)}</dt>
          <dd>{runPartText(part)}</dd>
        </div>
      ))}
    </dl>
  )
}

export function RunRow({ run }: { run: BackupRun }) {
  const failed = run.status === 'failed'
  const excluded = excludedText(run)
  return (
    <li className="backup-run" data-status={run.status}>
      <div className="backup-run-head">
        <StatusBadge tone={failed ? 'warning' : 'positive'}>{failed ? 'Failed' : 'Backed up'}</StatusBadge>
        <When value={run.started_at} />
        <span className="muted">{run.trigger === 'manual' ? 'Started by hand' : 'On schedule'}</span>
      </div>
      <ul className="record-facts">
        {failed ? null : <li>{runSummary(run)}</li>}
        <li>Took {formatDuration(run.started_at, run.finished_at)}</li>
        {run.pruned > 0 ? <li>{run.pruned === 1 ? '1 old backup removed' : `${run.pruned} old backups removed`}</li> : null}
      </ul>
      {failed ? null : <RunParts run={run} />}
      {excluded ? <p className="muted backup-fine">{excluded}</p> : null}
      <Skipped run={run} />
      {run.error ? (
        <div className="backup-run-error">
          {failed || pruneProblem(run.error) === null ? null : <p className="muted">The backup worked, but removing old backups did not:</p>}
          <ErrorText error={failed ? run.error : (pruneProblem(run.error) ?? run.error)} />
        </div>
      ) : null}
    </li>
  )
}

function Runs({ target }: { target: BackupTarget }) {
  const [runs, setRuns] = useState<BackupRun[] | null>(null)
  const [error, setError] = useState<string | null>(null)
  const [attempt, setAttempt] = useState(0)
  const lastRun = target.last_run?.id ?? ''

  useEffect(() => {
    let live = true
    listRuns(target.id)
      .then((next) => {
        if (live) {
          setRuns(next)
          setError(null)
        }
      })
      .catch((caught: unknown) => {
        if (live) setError(errorMessage(caught))
      })
    return () => {
      live = false
    }
  }, [target.id, lastRun, attempt])

  if (error) {
    return (
      <div className="backup-run-error">
        <p className="form-error">{error}</p>
        <Button onClick={() => { setError(null); setRuns(null); setAttempt((n) => n + 1) }}>Try again</Button>
      </div>
    )
  }
  if (!runs) return <p className="muted">Loading…</p>
  if (runs.length === 0) return <p className="muted">No backups have run yet.</p>
  return (
    <ul className="backup-runs" aria-label={`Recent backups of ${target.name}`}>
      {runs.map((run) => (
        <RunRow key={run.id} run={run} />
      ))}
    </ul>
  )
}

function Snapshots({ target }: { target: BackupTarget }) {
  const [snapshots, setSnapshots] = useState<Snapshot[] | null>(null)
  const [error, setError] = useState<string | null>(null)
  const [attempt, setAttempt] = useState(0)
  const lastSuccess = target.last_success?.id ?? ''

  useEffect(() => {
    let live = true
    listSnapshots(target.id)
      .then((next) => {
        if (live) {
          setSnapshots(next)
          setError(null)
        }
      })
      .catch((caught: unknown) => {
        if (live) setError(errorMessage(caught))
      })
    return () => {
      live = false
    }
  }, [target.id, lastSuccess, attempt])

  if (error) {
    return (
      <div className="backup-run-error">
        <p className="muted">Couldn't look at the storage.</p>
        <ErrorText error={error} />
        <Button onClick={() => { setError(null); setSnapshots(null); setAttempt((n) => n + 1) }}>Try again</Button>
      </div>
    )
  }
  if (!snapshots) {
    return (
      <p className="muted backup-loading">
        <span className="spinner" aria-hidden="true" /> Looking at the storage…
      </p>
    )
  }
  if (snapshots.length === 0) return <p className="muted">No backups are stored there yet.</p>
  return (
    <ul className="backup-snapshots" aria-label={`Backups stored at ${target.name}`}>
      {snapshots.map((snapshot) => (
        <li key={snapshot.id}>
          <strong>
            <When value={snapshot.time} />
          </strong>
          <span className="muted">
            {snapshot.error
              ? "Couldn't read what it holds."
              : [`${snapshot.files.toLocaleString()} files`, formatSize(snapshot.bytes), partsText(snapshot.parts)].filter(Boolean).join(' · ')}
          </span>
        </li>
      ))}
    </ul>
  )
}

type TargetCardProps = {
  target: BackupTarget
  scheduled: boolean
  onRun: (target: BackupTarget) => Promise<void>
  onEdit: (target: BackupTarget) => void
  /** Opens the settings at what is backed up; defaults to onEdit. */
  onChooseParts?: (target: BackupTarget) => void
  onSchedule: (target: BackupTarget) => void
  onTest: (target: BackupTarget) => Promise<void>
  onRemove: (target: BackupTarget) => Promise<void>
}

export function TargetCard({ target, scheduled, onRun, onEdit, onChooseParts = onEdit, onSchedule, onTest, onRemove }: TargetCardProps) {
  const state = targetState(target)
  const busy = isBusy(target)
  const failed = target.last_run?.status === 'failed' ? target.last_run : null
  const checkRepeats =
    failed !== null && !busy && explainError(target.check_error) === explainError(failed.error)
  return (
    <article className="backup-target" aria-labelledby={`backup-${target.id}`}>
      <div className="backup-target-head">
        <div className="backup-target-title">
          <h2 id={`backup-${target.id}`}>{target.name}</h2>
          <StatusBadge tone={state.tone}>{state.label}</StatusBadge>
        </div>
        <div className="record-actions">
          <Button data-variant="solid" disabled={busy || !scheduled} pendingAnnouncement="Starting" onClick={() => onRun(target)}>
            Back up now<span className="visually-hidden"> to {target.name}</span>
          </Button>
        </div>
      </div>

      <dl className="backup-facts">
        <div>
          <dt>Where</dt>
          <dd>
            {providerLabel(target)}: {placeText(target)}
          </dd>
        </div>
        <div>
          <dt>What</dt>
          <dd>
            {chosenPartsText(target.parts)}
            <div>
              <Button data-variant="ghost" className="backup-fact-action" onClick={() => onChooseParts(target)}>
                Choose what is backed up<span className="visually-hidden"> ({target.name})</span>
              </Button>
            </div>
          </dd>
        </div>
        <div>
          <dt>Schedule and keeping</dt>
          <dd>
            {scheduled ? scheduleText(target.schedule) : 'Only by hand on this server'}
            {scheduled && target.next_run ? (
              <span className="muted">
                {' '}
                · next <When value={target.next_run} />
              </span>
            ) : null}
            <br />
            <span className="muted">{retentionText(target.retention)}</span>
            <div>
              <Button data-variant="ghost" className="backup-fact-action" onClick={() => onSchedule(target)}>
                Schedule and keeping<span className="visually-hidden"> ({target.name})</span>
              </Button>
            </div>
          </dd>
        </div>
        <div>
          <dt>Last good backup</dt>
          <dd>
            {target.last_success ? (
              <>
                <When value={target.last_success.finished_at} />
                <span className="muted"> · {formatSize(target.last_success.bytes)}</span>
              </>
            ) : (
              <span className="muted">None yet</span>
            )}
          </dd>
        </div>
      </dl>

      <Progress target={target} />

      {!busy && failed ? (
        <div className="backup-alert" role="alert">
          <strong>
            The last backup failed (<When value={failed.finished_at} />)
          </strong>
          <ErrorText error={failed.error} />
        </div>
      ) : null}
      {!busy && !failed && target.overdue ? (
        <div className="backup-alert">
          <strong>No backup has worked for more than {target.schedule.alert_after_days} days.</strong>
        </div>
      ) : null}
      {target.check_error && target.checked_at && !checkRepeats ? (
        <div className="backup-alert">
          <strong>
            The last connection test failed (<When value={target.checked_at} />)
          </strong>
          <ErrorText error={target.check_error} />
        </div>
      ) : null}

      <Collapsible className="backup-more">
        <CollapsibleTrigger>Recent backups</CollapsibleTrigger>
        <CollapsiblePanel>
          <Runs target={target} />
        </CollapsiblePanel>
      </Collapsible>
      <Collapsible className="backup-more">
        <CollapsibleTrigger>Backups stored there</CollapsibleTrigger>
        <CollapsiblePanel>
          <Snapshots target={target} />
        </CollapsiblePanel>
      </Collapsible>

      <div className="backup-target-foot">
        <Button pendingAnnouncement="Testing" onClick={() => onTest(target)}>
          Test connection<span className="visually-hidden"> ({target.name})</span>
        </Button>
        <Button onClick={() => onEdit(target)}>
          Change settings<span className="visually-hidden"> ({target.name})</span>
        </Button>
        <Button data-variant="destructive" pendingAnnouncement="Removing" onClick={() => onRemove(target)}>
          Remove<span className="visually-hidden"> {target.name}</span>
        </Button>
      </div>
    </article>
  )
}
