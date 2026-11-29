import { confirm } from '@ui-sdk/react/alert-dialog'
import { Button } from '@ui-sdk/react/button'
import { Meter, MeterIndicator, MeterTrack } from '@ui-sdk/react/meter'
import { toast } from '@ui-sdk/react/toast'
import { useState } from 'react'
import { errorMessage } from '../../shared/api/index.ts'
import { formatDateTime } from '../../shared/format/index.ts'
import { useMutation, useQuery } from '../../shared/query/index.ts'
import { StatusBadge } from '../../shared/ui/index.ts'
import { cancelRestore, getRestore } from './api.ts'
import { mailKeys } from './queries.ts'
import { restoreActive, restoreSentence, restoreShare, restoreState } from './restore.ts'
import type { Mailbox } from './types.ts'

type Target = Pick<Mailbox, 'domain' | 'local_part' | 'address'>

const POLL_MS = 2000

// MailboxRestore shows the restore of a mailbox under way, or the last one, and asks again while it runs.
export function MailboxRestore({ target, onSettled }: { target: Target; onSettled: () => void }) {
  const restore = useQuery({
    queryKey: mailKeys.restore(target),
    queryFn: () => getRestore(target.domain, target.local_part),
    refetchInterval: (query) => (restoreActive(query.state.data ?? null) ? POLL_MS : false),
  })
  const stopRestore = useMutation({ mutationFn: (target: Target) => cancelRestore(target.domain, target.local_part) })
  const current = restore.status === 'success' ? restore.data : null
  const active = restoreActive(current)

  const [wasActive, setWasActive] = useState(active)
  if (active !== wasActive) {
    setWasActive(active)
    if (!active) onSettled()
  }

  async function cancel() {
    const yes = await confirm({
      title: 'Stop restoring?',
      description: 'Mail put back until now stays in the mailbox.',
      confirmLabel: 'Stop restoring',
      cancelLabel: 'Keep going',
    })
    if (!yes) return
    try {
      await stopRestore.mutateAsync(target)
      toast.success('Restoring was stopped.')
    } catch (error) {
      toast.error(errorMessage(error))
    }
    await restore.refetch()
  }

  if (!current) return null
  const state = restoreState(current)
  const share = restoreShare(current)
  return (
    <div className="import-jobs">
      <h4>Restore from backup</h4>
      <ul aria-label={`Restore of ${target.address}`}>
        <li className="import-job">
          <div className="import-job-head">
            <span className="import-job-source">Backup of {formatDateTime(current.snapshot_time)}</span>
            <StatusBadge tone={state.tone}>{state.label}</StatusBadge>
          </div>
          {share !== null && active ? (
            <Meter value={share} aria-label={`Progress of the restore of ${target.address}`}>
              <MeterTrack>
                <MeterIndicator />
              </MeterTrack>
            </Meter>
          ) : null}
          <p className="muted import-job-counts">
            {restoreSentence(current)}
            {current.finished_at
              ? ` Ended ${formatDateTime(current.finished_at)}.`
              : ` Started ${formatDateTime(current.started_at)}.`}
          </p>
          {current.left_out > 0 ? (
            <p className="muted">
              {current.left_out.toLocaleString('en')} {current.left_out === 1 ? 'message was' : 'messages were'} left out: marked
              as deleted, or too large.
            </p>
          ) : null}
          {current.renamed > 0 ? (
            <p className="muted">
              {current.renamed.toLocaleString('en')} {current.renamed === 1 ? 'folder got' : 'folders got'} another name, as
              the name was taken or too long below “{current.folder}”.
            </p>
          ) : null}
          {current.no_index ? (
            <p className="notice">
              The backup’s list of folders couldn’t be read, so the mail went into one folder without read marks.
            </p>
          ) : null}
          {current.error && current.state === 'failed' ? <p className="notice import-job-error">{current.error}</p> : null}
          {active ? (
            <div className="record-actions">
              <Button data-variant="destructive" onClick={cancel}>
                Stop restoring
                <span className="visually-hidden"> {target.address}</span>
              </Button>
            </div>
          ) : null}
        </li>
      </ul>
    </div>
  )
}
