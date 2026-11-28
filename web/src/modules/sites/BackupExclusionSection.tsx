import { Field, FieldDescription, FieldLabel } from '@ui-sdk/react/field'
import { Switch, SwitchThumb } from '@ui-sdk/react/switch'
import { toast } from '@ui-sdk/react/toast'
import { useState } from 'react'
import { errorMessage, isSavedButNotApplied } from '../../shared/api/index.ts'
import { Section } from '../../shared/ui/index.ts'
import { setSiteBackupExcluded } from './api.ts'
import type { Site } from './types.ts'

/**
 * Leaves the site out of every backup, or takes it in again. The page shows
 * it only while backups are set up and the person may change the site
 * (site.backups).
 */
export function BackupExclusionSection({ site, onChanged }: { site: Site; onChanged: () => Promise<void> }) {
  const [busy, setBusy] = useState(false)
  const excluded = site.backup_excluded === true

  async function change(next: boolean) {
    setBusy(true)
    try {
      await setSiteBackupExcluded(site.name, next)
      toast.success(
        next ? `${site.name} is left out of backups from now on.` : `${site.name} is backed up again from the next backup on.`,
      )
    } catch (error) {
      if (isSavedButNotApplied(error)) toast.warning(errorMessage(error))
      else toast.error(errorMessage(error))
    }
    await onChanged()
    setBusy(false)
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
