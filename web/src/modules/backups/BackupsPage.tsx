import { confirm } from '@ui-sdk/react/alert-dialog'
import { Button } from '@ui-sdk/react/button'
import { toast } from '@ui-sdk/react/toast'
import { useEffect, useState } from 'react'
import { ApiError, errorMessage } from '../../shared/api/index.ts'
import { usePageTitle, useResource } from '../../shared/hooks/index.ts'
import { EmptyState, ErrorState, LoadingState, PageHeader } from '../../shared/ui/index.ts'
import {
  addTarget,
  getBackups,
  removeTarget,
  runNow,
  setRetention,
  setSchedule,
  testTarget,
  updateTarget,
  type BackupStatus,
  type BackupTarget,
} from './api.ts'
import { RecoveryKeyDialog } from './RecoveryKeyDialog.tsx'
import { explainError, isBusy } from './rules.ts'
import { ScheduleDialog, type ScheduleChange } from './ScheduleDialog.tsx'
import { TargetCard } from './TargetCard.tsx'
import { TargetDialog, type SaveRequest } from './TargetDialog.tsx'

const TITLE = 'Backups'
const DESCRIPTION = 'Copies of your sites, e-mail and settings, kept somewhere other than this server.'
const POLL_BUSY = 3000

type Dialog = { kind: 'add' } | { kind: 'edit'; target: BackupTarget } | null

export function Notices({ status }: { status: BackupStatus }) {
  return (
    <>
      {status.scheduled ? null : (
        <p className="notice backup-notice">
          This server wasn't installed with the installer, so backups don't run on their own here and can't be started
          from this page.
        </p>
      )}
      {status.can_connect ? null : (
        <p className="notice backup-notice">Places for backups can't be set up on this server.</p>
      )}
    </>
  )
}

export function BackupsPage() {
  const backups = useResource(getBackups, 'backups')
  const [dialog, setDialog] = useState<Dialog>(null)
  const [dialogOpen, setDialogOpen] = useState(false)
  const [scheduleFor, setScheduleFor] = useState<BackupTarget | null>(null)
  const [recoveryKey, setRecoveryKey] = useState<string | null>(null)
  usePageTitle(TITLE)

  const status = backups.status === 'ready' ? backups.data : null
  const anyBusy = status?.targets.some(isBusy) ?? false
  const { reload } = backups

  // While a backup waits or runs, look again every few seconds.
  useEffect(() => {
    if (!anyBusy) return
    const timer = setInterval(() => void reload(), POLL_BUSY)
    return () => clearInterval(timer)
  }, [anyBusy, reload])

  function openDialog(next: Exclude<Dialog, null>) {
    setDialog(next)
    setDialogOpen(true)
  }

  async function save(request: SaveRequest) {
    if (dialog?.kind === 'edit') {
      const target = dialog.target
      const change: { name?: string; settings?: SaveRequest['settings'] } = {}
      if (request.name !== target.name) change.name = request.name
      if (request.settingsChanged) change.settings = request.settings
      if (change.name !== undefined || change.settings) await updateTarget(target.id, change)
      setDialogOpen(false)
      toast.success(`${request.name} was saved.`)
    } else {
      const added = await addTarget({ name: request.name, settings: request.settings })
      setDialogOpen(false)
      if (added.recovery_key) setRecoveryKey(added.recovery_key)
      else toast.success(`${request.name} is set up. The first backup runs at the next scheduled time.`)
    }
    await reload()
  }

  async function run(target: BackupTarget) {
    try {
      await runNow(target.id)
      toast.success('The backup starts in a few seconds.')
    } catch (error) {
      if (error instanceof ApiError && error.status === 409) toast.error('A backup is already waiting or running.')
      else toast.error(errorMessage(error))
    }
    await reload()
  }

  async function test(target: BackupTarget) {
    try {
      const result = await testTarget(target.id)
      if (result.ok) toast.success(`${target.name} can be reached and its backups are there.`)
      else toast.error(explainError(result.error ?? '').summary)
    } catch (error) {
      toast.error(errorMessage(error))
    }
    await reload()
  }

  async function remove(target: BackupTarget) {
    const yes = await confirm({
      title: `Remove ${target.name}?`,
      description:
        'No more backups go there. The backups already stored there stay at the provider: delete them there if you no longer need them. Adding the same place again later picks them up again.',
      confirmLabel: 'Remove',
      cancelLabel: 'Cancel',
    })
    if (!yes) return
    try {
      await removeTarget(target.id)
      toast.success(`${target.name} was removed.`)
    } catch (error) {
      toast.error(errorMessage(error))
    }
    await reload()
  }

  async function saveSchedule(change: ScheduleChange) {
    if (!scheduleFor) return
    if (change.schedule) await setSchedule(scheduleFor.id, change.schedule)
    if (change.retention) await setRetention(scheduleFor.id, change.retention)
    setScheduleFor(null)
    if (change.schedule || change.retention) toast.success('Saved.')
    await reload()
  }

  const canAdd = status?.can_connect ?? false
  const hasTargets = (status?.targets.length ?? 0) > 0
  return (
    <>
      <PageHeader
        title={TITLE}
        description={DESCRIPTION}
        actions={
          hasTargets && canAdd ? (
            <Button onClick={() => openDialog({ kind: 'add' })}>Add another place</Button>
          ) : null
        }
      />
      {backups.status === 'loading' ? <LoadingState label="Loading backups…" /> : null}
      {backups.status === 'error' ? (
        <ErrorState title="Couldn't load the backups" message={errorMessage(backups.error)} onRetry={backups.retry} />
      ) : null}
      {status ? (
        <>
          <Notices status={status} />
          {hasTargets ? (
            <div className="backup-targets">
              {status.targets.map((target) => (
                <TargetCard
                  key={target.id}
                  target={target}
                  scheduled={status.scheduled}
                  onRun={run}
                  onEdit={(t) => openDialog({ kind: 'edit', target: t })}
                  onSchedule={setScheduleFor}
                  onTest={test}
                  onRemove={remove}
                />
              ))}
            </div>
          ) : (
            <EmptyState
              title="No backups leave this server yet"
              description="If this server breaks or is lost, everything on it is gone with it. A copy somewhere else, made every night, lets you bring your sites and e-mail back."
              action={
                canAdd ? (
                  <Button data-variant="solid" onClick={() => openDialog({ kind: 'add' })}>
                    Set up backups
                  </Button>
                ) : null
              }
            />
          )}
        </>
      ) : null}
      <TargetDialog
        open={dialogOpen}
        target={dialog?.kind === 'edit' ? dialog.target : null}
        first={!status?.recovery_key_set}
        onOpenChange={setDialogOpen}
        onSubmit={save}
      />
      <ScheduleDialog target={scheduleFor} onClose={() => setScheduleFor(null)} onSubmit={saveSchedule} />
      <RecoveryKeyDialog
        recoveryKey={recoveryKey}
        serverName={window.location.hostname}
        onDone={() => {
          setRecoveryKey(null)
          toast.success('Backups are set up. The first one runs at the next scheduled time, or start one now.')
        }}
      />
    </>
  )
}
