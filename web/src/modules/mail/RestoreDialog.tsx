import { Button } from '@ui-sdk/react/button'
import { DialogClose } from '@ui-sdk/react/dialog'
import { Field, FieldDescription, FieldError, FieldLabel } from '@ui-sdk/react/field'
import { Input } from '@ui-sdk/react/input'
import { Radio, RadioGroup, RadioIndicator } from '@ui-sdk/react/radio'
import { useState, type FormEvent } from 'react'
import { errorMessage } from '../../shared/api/index.ts'
import { formatDateTime } from '../../shared/format/index.ts'
import { useMutation, useQuery } from '../../shared/query/index.ts'
import { FormDialog, LoadingState } from '../../shared/ui/index.ts'
import { listMailboxBackups, startRestore } from './api.ts'
import { mailKeys } from './queries.ts'
import { defaultRestoreFolder, RESTORE_FOLDER_MAX, validateRestoreFolder } from './restore.ts'
import type { MailboxBackup, MailboxBackups, Mailbox } from './types.ts'

type Target = Pick<Mailbox, 'domain' | 'local_part' | 'address'>

const keyOf = (backup: MailboxBackup) => `${backup.target}/${backup.snapshot}`

function RestoreForm({ target, backups, onStarted }: { target: Target; backups: MailboxBackups; onStarted: () => void }) {
  const [chosen, setChosen] = useState(backups.backups[0] ? keyOf(backups.backups[0]) : '')
  const [folder, setFolder] = useState(() => defaultRestoreFolder(new Date()))
  const [errors, setErrors] = useState<{ folder?: string; form?: string }>({})
  const [busy, setBusy] = useState(false)
  const restore = useMutation({
    mutationFn: ({ backup, folder }: { backup: MailboxBackup; folder: string }) =>
      startRestore(target.domain, target.local_part, backup.target, backup.snapshot, folder),
  })
  const several = new Set(backups.backups.map((b) => b.target)).size > 1

  async function submit(event: FormEvent<HTMLFormElement>) {
    event.preventDefault()
    const backup = backups.backups.find((b) => keyOf(b) === chosen)
    const problem = validateRestoreFolder(folder)
    if (problem || !backup) {
      setErrors({
        folder: problem ?? undefined,
        form: backup ? undefined : 'Choose a backup.',
      })
      return
    }
    setBusy(true)
    try {
      await restore.mutateAsync({ backup, folder: folder.trim() })
      onStarted()
    } catch (failure) {
      setErrors({ form: errorMessage(failure) })
      setBusy(false)
    }
  }

  return (
    <form className="form" onSubmit={submit} noValidate>
      {backups.unavailable.map((u) => (
        <p key={u.target} className="notice">
          The backups at “{u.target_name}” couldn’t be read: {u.error}
        </p>
      ))}
      <Field>
        <FieldLabel>Backup</FieldLabel>
        <RadioGroup value={chosen} onValueChange={(value) => value && setChosen(value as string)}>
          {backups.backups.map((backup) => (
            <Field key={keyOf(backup)}>
              <Radio value={keyOf(backup)}>
                <RadioIndicator />
              </Radio>
              <div className="choice-text">
                <FieldLabel>{formatDateTime(backup.time)}</FieldLabel>
                {several ? <FieldDescription>{backup.target_name}</FieldDescription> : null}
              </div>
            </Field>
          ))}
        </RadioGroup>
      </Field>
      <Field name="folder" invalid={errors.folder ? true : undefined}>
        <FieldLabel>New folder</FieldLabel>
        <Input
          value={folder}
          maxLength={RESTORE_FOLDER_MAX}
          autoComplete="off"
          onValueChange={(value) => {
            setFolder(value)
            setErrors({})
          }}
        />
        <FieldDescription>The folders of the backup go below it. Mail in the mailbox now stays as it is.</FieldDescription>
        {errors.folder ? <FieldError match>{errors.folder}</FieldError> : null}
      </Field>
      {errors.form ? <p className="form-error">{errors.form}</p> : null}
      <div className="form-actions">
        <DialogClose disabled={busy}>Cancel</DialogClose>
        <Button type="submit" data-variant="solid" disabled={busy}>
          {busy ? 'Starting…' : 'Restore'}
        </Button>
      </div>
    </form>
  )
}

function RestoreBody({ target, onStarted }: { target: Target; onStarted: () => void }) {
  const backups = useQuery({
    queryKey: mailKeys.backups(target),
    queryFn: () => listMailboxBackups(target.domain, target.local_part),
    // Looking at the backup storage is slow and a change in the panel doesn't alter what it holds.
    meta: { refreshAfterChanges: false },
  })
  if (backups.status === 'pending') return <LoadingState label="Looking for backups…" />
  if (backups.status === 'error') {
    return (
      <>
        <p className="form-error">{errorMessage(backups.error)}</p>
        <div className="form-actions">
          <DialogClose>Close</DialogClose>
        </div>
      </>
    )
  }
  if (backups.data.backups.length === 0) {
    return (
      <>
        {backups.data.unavailable.map((u) => (
          <p key={u.target} className="notice">
            The backups at “{u.target_name}” couldn’t be read: {u.error}
          </p>
        ))}
        <p className="muted">There is no backup with mail of {target.address} yet.</p>
        <div className="form-actions">
          <DialogClose>Close</DialogClose>
        </div>
      </>
    )
  }
  return <RestoreForm target={target} backups={backups.data} onStarted={onStarted} />
}

export function RestoreDialog({
  target,
  onClose,
  onStarted,
}: {
  target: Target | null
  onClose: () => void
  onStarted: () => void
}) {
  return (
    <FormDialog
      open={target !== null}
      onOpenChange={(open) => {
        if (!open) onClose()
      }}
      title={target ? `Restore mail of ${target.address}` : 'Restore mail'}
      description="Choose a backup. Its mail is put back into a new folder, with the folders, read marks and dates it had then."
    >
      {target ? <RestoreBody target={target} onStarted={onStarted} /> : <span />}
    </FormDialog>
  )
}
