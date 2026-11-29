import { Field, FieldDescription, FieldLabel } from '@ui-sdk/react/field'
import { Switch, SwitchThumb } from '@ui-sdk/react/switch'
import { useState } from 'react'
import { useMutation } from '../../shared/query/index.ts'
import { setMailboxBackupExcluded } from './api.ts'
import { changeMailboxBackup } from './backupExclusion.ts'
import type { Mailbox } from './types.ts'

// MailboxBackupSwitch leaves a mailbox out of every backup, or takes it in
// again. The page shows it only where the panel offers it
// (mailbox.backup_exclusion_offered).
export function MailboxBackupSwitch({ mailbox, onChanged }: { mailbox: Mailbox; onChanged: () => Promise<void> }) {
  const [busy, setBusy] = useState(false)
  const saveBackup = useMutation({
    mutationFn: ({ id, excluded }: { id: string; excluded: boolean }) => setMailboxBackupExcluded(id, excluded),
    meta: { errorToast: true },
  })
  const excluded = mailbox.backup_excluded === true

  async function change(next: boolean) {
    setBusy(true)
    try {
      await changeMailboxBackup(mailbox, next, onChanged, (excluded) =>
        saveBackup.mutateAsync({ id: mailbox.id, excluded }),
      )
    } finally {
      setBusy(false)
    }
  }

  return (
    <Field className="mail-apps-switch mail-backup-switch">
      <Switch checked={excluded} disabled={busy} onCheckedChange={(next) => void change(next === true)}>
        <SwitchThumb />
      </Switch>
      <div className="choice-text">
        <FieldLabel>
          Leave<span className="visually-hidden"> {mailbox.address}</span> out of backups
        </FieldLabel>
        <FieldDescription>
          Its mail, calendars and contacts are not in backups made from now on, so they can't be brought back from
          there.
        </FieldDescription>
      </div>
    </Field>
  )
}
