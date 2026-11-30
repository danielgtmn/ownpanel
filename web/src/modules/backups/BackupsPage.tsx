import { confirm } from '@ui-sdk/react/alert-dialog'
import { Button } from '@ui-sdk/react/button'
import { toast } from '@ui-sdk/react/toast'
import { useEffect, useRef, useState } from 'react'
import { ApiError, errorMessage } from '../../shared/api/index.ts'
import { fetchRecoveryKey, showRecoveryKey, usePendingRecoveryKey } from '../../shared/backups/index.ts'
import { AREA } from '../../shared/areas/index.ts'
import { usePageTitle } from '../../shared/hooks/index.ts'
import { useMutation, useQuery, wentThrough } from '../../shared/query/index.ts'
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
import { explainError, isBusy, scheduleSavedText, targetChange, type TargetChange } from './rules.ts'
import { LeaveOutHint, RestoreHint } from './PartsChoice.tsx'
import { ScheduleDialog, type ScheduleChange } from './ScheduleDialog.tsx'
import { TargetCard } from './TargetCard.tsx'
import { TargetDialog, type SaveRequest } from './TargetDialog.tsx'

const TITLE = AREA.backups
const DESCRIPTION = 'Copies of your sites, databases and settings, kept somewhere other than this server.'
const POLL_BUSY = 3000

type Dialog = { kind: 'add' } | { kind: 'edit'; target: BackupTarget; atParts?: boolean } | null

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
  const backups = useQuery({
    queryKey: ['backups'],
    queryFn: getBackups,
    // While a backup waits or runs, look again every few seconds.
    refetchInterval: (query) => (query.state.data?.targets.some(isBusy) ? POLL_BUSY : false),
    refetchIntervalInBackground: true,
  })
  const [dialog, setDialog] = useState<Dialog>(null)
  const [dialogOpen, setDialogOpen] = useState(false)
  const [scheduleFor, setScheduleFor] = useState<BackupTarget | null>(null)
  usePageTitle(TITLE)
  // The settings carry passwords and keys, and adding answers the recovery key (shown above the pages,
  // never from here): nothing of them is kept once the change is done.
  const editTarget = useMutation({
    mutationFn: ({ id, change }: { id: string; change: TargetChange }) => updateTarget(id, change),
    gcTime: 0,
  })
  // The recovery key of a new place is shown as soon as the answer is there, before the refresh after
  // the change loads a state that asks for it again.
  const createTarget = useMutation({
    mutationFn: addTarget,
    gcTime: 0,
    onSuccess: (added) => {
      if (added.recovery_key) showRecoveryKey(added.recovery_key)
    },
  })
  const startBackup = useMutation({
    mutationFn: runNow,
    meta: {
      errorToast: (error) =>
        error instanceof ApiError && error.status === 409 ? 'A backup is already waiting or running.' : undefined,
    },
  })
  const testPlace = useMutation({ mutationFn: testTarget, meta: { errorToast: true } })
  const removePlace = useMutation({ mutationFn: removeTarget, meta: { errorToast: true } })
  // Schedule first, then how long backups are kept, as two requests.
  const saveTimes = useMutation({
    mutationFn: async ({ id, change }: { id: string; change: ScheduleChange }) => {
      if (change.schedule) await setSchedule(id, change.schedule)
      if (change.retention) await setRetention(id, change.retention)
    },
  })

  // The last list that loaded: a failed look again keeps it on screen (and polling going) with a notice.
  const status = backups.data ?? null
  // When it loaded: each load counts as a state of its own, even if nothing in it changed.
  const loadedAt = backups.dataUpdatedAt
  const reloadFailed = backups.status === 'error' && status !== null
  const { refetch } = backups
  async function reload() {
    await refetch()
  }

  // A recovery key nobody confirmed as kept safe yet (the page was reloaded,
  // the answer that carried it got lost, another admin set backups up) is
  // fetched and shown again, once for each state the page loaded. A newer
  // state from looking again doesn't cancel a fetch under way: it would
  // start over with every look and might never finish.
  const pendingKey = usePendingRecoveryKey()
  const fetchedFor = useRef<number | null>(null)
  const fetchingKey = useRef(false)
  const mounted = useRef(false)
  const [keyProblem, setKeyProblem] = useState<string | null>(null)
  useEffect(() => {
    mounted.current = true
    return () => {
      mounted.current = false
    }
  }, [])
  useEffect(() => {
    if (!status?.recovery_key_unconfirmed || fetchedFor.current === loadedAt || fetchingKey.current) return
    fetchedFor.current = loadedAt
    // The key on screen already is the one this state speaks of.
    if (pendingKey !== null) return
    fetchingKey.current = true
    fetchRecoveryKey()
      .then(
        (key) => {
          // Shown above the pages, so it is shown even if this page was left meanwhile.
          if (key) showRecoveryKey(key)
          if (mounted.current) setKeyProblem(null)
        },
        (error: unknown) => {
          if (!mounted.current) return
          setKeyProblem(
            error instanceof ApiError && error.status === 403
              ? 'Sign in with your password to see the recovery key.'
              : "The recovery key couldn't be loaded. Reload the page to try again.",
          )
        },
      )
      .finally(() => {
        fetchingKey.current = false
      })
  }, [status, loadedAt, pendingKey])

  // Once the key was confirmed, the page shows the state that follows.
  const hadKey = useRef(false)
  useEffect(() => {
    if (pendingKey !== null) hadKey.current = true
    else if (hadKey.current) {
      hadKey.current = false
      void refetch()
    }
  }, [pendingKey, refetch])

  function openDialog(next: Exclude<Dialog, null>) {
    setDialog(next)
    setDialogOpen(true)
  }

  async function save(request: SaveRequest) {
    if (dialog?.kind === 'edit') {
      const change = targetChange(dialog.target, request.name, request.settings, request.settingsChanged, request.parts)
      if (change) await editTarget.mutateAsync({ id: dialog.target.id, change })
      setDialogOpen(false)
      toast.success(`${request.name} was saved.`)
    } else {
      // When the answer got lost, the place may be set up anyway: the state loaded after the change
      // brings its recovery key back.
      const added = await createTarget.mutateAsync({ name: request.name, settings: request.settings, parts: request.parts })
      setDialogOpen(false)
      // The recovery key is shown above the pages (createTarget), so it survives this page being left.
      if (!added.recovery_key) toast.success(`${request.name} is set up. The first backup runs at the next scheduled time.`)
    }
  }

  async function run(target: BackupTarget) {
    if (await wentThrough(startBackup.mutateAsync(target.id))) toast.success('The backup starts in a few seconds.')
  }

  async function test(target: BackupTarget) {
    // A failed request shows its own toast (meta.errorToast): undefined then.
    const result = await testPlace.mutateAsync(target.id).catch(() => undefined)
    if (result?.ok) toast.success(`${target.name} can be reached and its backups are there.`)
    else if (result) toast.error(explainError(result.error ?? ''))
  }

  async function remove(target: BackupTarget) {
    const yes = await confirm({
      title: `Remove ${target.name}?`,
      description:
        'No more backups go there. The backups already stored there stay at the provider: delete them there if you no longer need them. Adding the same place again later picks them up again.',
      confirmLabel: 'Remove place',
      cancelLabel: 'Cancel',
    })
    if (!yes) return
    if (await wentThrough(removePlace.mutateAsync(target.id))) toast.success(`${target.name} was removed.`)
  }

  async function saveSchedule(change: ScheduleChange) {
    if (!scheduleFor) return
    const name = scheduleFor.name
    // Even if only part of it was saved, the page shows what is stored now (the refresh after every change).
    await saveTimes.mutateAsync({ id: scheduleFor.id, change })
    setScheduleFor(null)
    const saved = scheduleSavedText(name, change)
    if (saved) toast.success(saved)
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
            <Button onClick={() => openDialog({ kind: 'add' })}>Add place</Button>
          ) : null
        }
      />
      {backups.status === 'pending' ? <LoadingState label="Loading backups…" /> : null}
      {backups.status === 'error' && !status ? (
        <ErrorState title="Couldn't load the backups" message={errorMessage(backups.error)} onRetry={() => backups.refetch()} />
      ) : null}
      {status ? (
        <>
          {reloadFailed ? (
            <p className="notice backup-notice" role="status">
              Couldn't load the latest state of the backups, so what you see may be out of date.{' '}
              <Button data-variant="ghost" onClick={() => void reload()}>
                Try again
              </Button>
            </p>
          ) : null}
          <Notices status={status} />
          {keyProblem ? (
            <p className="notice backup-notice" role="alert">
              {keyProblem}
            </p>
          ) : null}
          {hasTargets ? (
            <div className="backup-targets">
              {status.targets.map((target) => (
                <TargetCard
                  key={target.id}
                  target={target}
                  scheduled={status.scheduled}
                  onRun={run}
                  onEdit={(t) => openDialog({ kind: 'edit', target: t })}
                  onChooseParts={(t) => openDialog({ kind: 'edit', target: t, atParts: true })}
                  onSchedule={setScheduleFor}
                  onTest={test}
                  onRemove={remove}
                />
              ))}
              <LeaveOutHint />
              <RestoreHint />
            </div>
          ) : (
            <EmptyState
              title="No backups leave this server yet"
              description="If this server breaks or is lost, everything on it is gone with it. A copy somewhere else, made every night, lets you bring your sites and data back."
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
        atParts={dialog?.kind === 'edit' && dialog.atParts === true}
        first={!status?.recovery_key_set}
        onOpenChange={setDialogOpen}
        onSubmit={save}
      />
      <ScheduleDialog target={scheduleFor} onClose={() => setScheduleFor(null)} onSubmit={saveSchedule} />
    </>
  )
}
