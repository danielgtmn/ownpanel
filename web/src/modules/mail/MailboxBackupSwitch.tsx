import { Field, FieldDescription, FieldLabel } from '@ui-sdk/react/field'
import { Switch, SwitchThumb } from '@ui-sdk/react/switch'
import { toast } from '@ui-sdk/react/toast'
import { useState } from 'react'
import { errorMessage, isSavedButNotApplied } from '../../shared/api/index.ts'
import { setMailboxBackupExcluded } from './api.ts'
import type { Mailbox } from './types.ts'

// MailboxBackupSwitch leaves a mailbox out of every backup, or takes it in
// again. The page shows it only while backups are set up (or not known to
// be missing) and for a mailbox that is already left out.
export function MailboxBackupSwitch({ mailbox, onChanged }: { mailbox: Mailbox; onChanged: () => Promise<void> }) {
  const [busy, setBusy] = useState(false)
  const excluded = mailbox.backup_excluded === true

  async function change(next: boolean) {
    setBusy(true)
    try {
      await setMailboxBackupExcluded(mailbox.id, next)
      toast.success(
        next
          ? `${mailbox.address} is left out of backups from now on.`
          : `${mailbox.address} is backed up again from the next backup on.`,
      )
    } catch (error) {
      if (isSavedButNotApplied(error)) toast.warning(errorMessage(error))
      else toast.error(errorMessage(error))
    }
    await onChanged()
    setBusy(false)
  }

  return (
    <Field className="mail-apps-switch mail-backup-switch">
      <Switch checked={excluded} disabled={busy} onCheckedChange={(next) => void change(next === true)}>
        <SwitchThumb />
      </Switch>
      <div className="choice-text">
        <FieldLabel>Leave out of backups</FieldLabel>
        <FieldDescription>
          Its mail, calendars and contacts are not in backups made from now on, so they can't be brought back from
          there.
        </FieldDescription>
      </div>
    </Field>
  )
}
