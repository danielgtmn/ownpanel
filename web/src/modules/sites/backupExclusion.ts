import { confirm } from '@ui-sdk/react/alert-dialog'
import { toast } from '@ui-sdk/react/toast'
import { errorMessage } from '../../shared/api/index.ts'
import { setSiteBackupExcluded } from './api.ts'
import type { Site } from './types.ts'

/**
 * Leaves a site out of backups (after asking) or takes it in again (at
 * once), then reloads. False when the person said no.
 */
export async function changeSiteBackup(name: string, excluded: boolean, onChanged: () => Promise<void>): Promise<boolean> {
  if (excluded) {
    const yes = await confirm({
      title: `Leave ${name} out of backups?`,
      description:
        "Its versions won't be in backups made from now on, so they can't be brought back from there. Backups made before keep what they hold.",
      confirmLabel: 'Leave out',
      cancelLabel: 'Cancel',
    })
    if (!yes) return false
  }
  try {
    await setSiteBackupExcluded(name, excluded)
    toast.success(excluded ? `${name} is left out of backups from now on.` : `${name} is backed up again from the next backup on.`)
  } catch (error) {
    toast.error(errorMessage(error))
  }
  await onChanged()
  return true
}

/**
 * Whether the site page shows the switch that leaves the site out of
 * backups: where the panel offers it (the person may change the site and a
 * target backs up sites, or it is left out already). Not the same as
 * site.backups, which also counts targets that no longer back up sites.
 */
export function showsSiteBackupSwitch(site: Site): boolean {
  return site.backup_exclusion_offered === true
}
