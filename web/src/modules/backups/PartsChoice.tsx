import { Checkbox, CheckboxIndicator } from '@ui-sdk/react/checkbox'
import { Field, FieldDescription, FieldLabel } from '@ui-sdk/react/field'
import { ALL_PARTS, type BackupPart } from './api.ts'
import { normalParts, PART_INFO } from './rules.ts'

// Where single sites and mailboxes are left out of every backup.
export function LeaveOutHint() {
  return (
    <p className="muted backup-fine">
      Single sites and mailboxes can be left out of every backup on their own pages, under{' '}
      <a className="inline-link" href="#/sites">
        Sites
      </a>{' '}
      and{' '}
      <a className="inline-link" href="#/mail">
        E-mail
      </a>
      .
    </p>
  )
}

// What a place backs up. The panel settings are always part of it: they
// are shown ticked and can't be unticked.
export function PartsChoice({
  value,
  disabled,
  onChange,
}: {
  value: readonly BackupPart[]
  disabled?: boolean
  onChange: (parts: BackupPart[]) => void
}) {
  return (
    <fieldset className="backup-fieldset backup-parts">
      <legend>What is backed up</legend>
      {ALL_PARTS.map((part) => {
        const always = part === 'panel'
        return (
          <Field key={part} className="backup-part" disabled={disabled || always}>
            <Checkbox
              checked={always || value.includes(part)}
              disabled={disabled || always}
              onCheckedChange={(next) =>
                onChange(normalParts(next === true ? [...value, part] : value.filter((p) => p !== part)))
              }
            >
              <CheckboxIndicator />
            </Checkbox>
            <div className="choice-text">
              <FieldLabel>{PART_INFO[part].label}</FieldLabel>
              <FieldDescription>{PART_INFO[part].description}</FieldDescription>
            </div>
          </Field>
        )
      })}
      <LeaveOutHint />
    </fieldset>
  )
}
