import { confirm } from '@ui-sdk/react/alert-dialog'
import { toast } from '@ui-sdk/react/toast'
import { wentThrough } from '../../shared/query/index.ts'
import type { Mailbox } from './types.ts'

// changeMailboxBackup leaves a mailbox out of backups (after asking) or
// takes it in again (at once), then reloads. False when the person said no.
// save sends the change: the component's mutation, which shows a failure
// itself (meta.errorToast).
export async function changeMailboxBackup(
  mailbox: Pick<Mailbox, 'id' | 'address'>,
  excluded: boolean,
  onChanged: () => Promise<void>,
  save: (excluded: boolean) => Promise<unknown>,
): Promise<boolean> {
  if (excluded) {
    const yes = await confirm({
      title: `Leave ${mailbox.address} out of backups?`,
      description:
        "Its mail, calendars and contacts won't be in backups made from now on, so they can't be brought back from there. Backups made before keep what they hold.",
      confirmLabel: 'Leave out',
      cancelLabel: 'Cancel',
    })
    if (!yes) return false
  }
  if (await wentThrough(save(excluded))) {
    toast.success(
      excluded
        ? `${mailbox.address} is left out of backups from now on.`
        : `${mailbox.address} is backed up again from the next backup on.`,
    )
  }
  await onChanged()
  return true
}
