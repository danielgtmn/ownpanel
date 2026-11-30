import { Button } from '@ui-sdk/react/button'
import { Checkbox, CheckboxIndicator } from '@ui-sdk/react/checkbox'
import { DialogClose } from '@ui-sdk/react/dialog'
import { Field, FieldDescription, FieldLabel } from '@ui-sdk/react/field'
import { useState, type FormEvent } from 'react'
import { FormDialog } from '../../shared/ui/index.ts'
import type { SiteDatabase } from './api.ts'

type Props = {
  site: string
  open: boolean
  // What goes with the app (deleteDataText).
  dataText: string
  databases: SiteDatabase[]
  pending: boolean
  onOpenChange: (open: boolean) => void
  onDelete: (databases: string[]) => void
}

// Deleting an app site that uses databases: those only it uses can go with it, the others stay.
export function DeleteSiteDialog({ site, open, dataText, databases, pending, onOpenChange, onDelete }: Props) {
  return (
    <FormDialog open={open} onOpenChange={onOpenChange} title={`Delete ${site}?`} description={`The site goes offline. ${dataText} This can't be undone.`}>
      <DeleteForm databases={databases} pending={pending} onDelete={onDelete} />
    </FormDialog>
  )
}

export function DeleteForm({ databases, pending, onDelete }: Pick<Props, 'databases' | 'pending' | 'onDelete'>) {
  const [chosen, setChosen] = useState<string[]>([])
  const own = databases.filter((d) => d.can_delete)
  const kept = databases.filter((d) => !d.can_delete)

  function submit(event: FormEvent<HTMLFormElement>) {
    event.preventDefault()
    onDelete(chosen)
  }

  return (
    <form className="form" onSubmit={submit} noValidate>
      {own.length > 0 ? (
        <fieldset className="delete-choice">
          <legend>Databases only this app uses</legend>
          {own.map((d) => (
            <Field key={d.name} className="delete-choice-item">
              <Checkbox
                checked={chosen.includes(d.name)}
                onCheckedChange={(next) => setChosen((c) => (next === true ? [...c, d.name] : c.filter((n) => n !== d.name)))}
              >
                <CheckboxIndicator />
              </Checkbox>
              <div className="choice-text">
                <FieldLabel>Delete {d.name} too</FieldLabel>
                <FieldDescription>
                  {d.engine_label}, with all its data. Left unticked, it stays and can be linked to another app.
                </FieldDescription>
              </div>
            </Field>
          ))}
        </fieldset>
      ) : null}
      {keptText(kept.filter((d) => !d.only), 'other apps use it too.', 'other apps use them too.')}
      {keptText(kept.filter((d) => d.only), "you can't delete it.", "you can't delete them.")}
      <div className="form-actions">
        <DialogClose disabled={pending}>Cancel</DialogClose>
        <Button type="submit" data-variant="destructive" disabled={pending}>
          {pending ? 'Deleting…' : chosen.length > 0 ? `Delete site and ${chosen.length === 1 ? 'database' : `${chosen.length} databases`}` : 'Delete site'}
        </Button>
      </div>
    </form>
  )
}

// The databases that stay for one reason: "a and b stay: other apps use them too."
function keptText(databases: SiteDatabase[], one: string, more: string) {
  if (databases.length === 0) return null
  const names = databases.map((d) => d.name)
  const list = names.length === 1 ? names[0] : `${names.slice(0, -1).join(', ')} and ${names[names.length - 1]}`
  return (
    <p className="muted">
      {list} {names.length === 1 ? `stays: ${one}` : `stay: ${more}`}
    </p>
  )
}
