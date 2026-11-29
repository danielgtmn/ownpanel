import { Field, FieldDescription, FieldLabel } from '@ui-sdk/react/field'
import { Switch, SwitchThumb } from '@ui-sdk/react/switch'
import { useState } from 'react'
import { useMutation } from '../../shared/query/index.ts'
import { Section } from '../../shared/ui/index.ts'
import { setSiteBackupExcluded } from './api.ts'
import { changeSiteBackup } from './backupExclusion.ts'
import type { Site } from './types.ts'

/**
 * Leaves the site out of every backup, or takes it in again. The page shows
 * it only where the panel offers it (site.backup_exclusion_offered): the
 * person may change the site and a target backs up sites, or the site is
 * left out already.
 */
export function BackupExclusionSection({ site, onChanged }: { site: Site; onChanged: () => Promise<void> }) {
  const [busy, setBusy] = useState(false)
  const excluded = site.backup_excluded === true
  const saveExcluded = useMutation({
    mutationFn: (next: boolean) => setSiteBackupExcluded(site.name, next),
    meta: { errorToast: true },
  })

  async function change(next: boolean) {
    setBusy(true)
    try {
      await changeSiteBackup(site.name, next, saveExcluded.mutateAsync, onChanged)
    } finally {
      setBusy(false)
    }
  }

  return (
    <Section title="Backups">
      <Field className="site-switch">
        <Switch checked={excluded} disabled={busy} onCheckedChange={(next) => void change(next === true)}>
          <SwitchThumb />
        </Switch>
        <div className="choice-text">
          <FieldLabel>Leave out of backups</FieldLabel>
          <FieldDescription>
            The site’s versions are not in backups made from now on, so they can’t be brought back from there. Good for a
            site that is built again from its repository anyway.
          </FieldDescription>
        </div>
      </Field>
    </Section>
  )
}
