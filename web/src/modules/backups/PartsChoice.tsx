import { Checkbox, CheckboxIndicator } from '@ui-sdk/react/checkbox'
import { Field, FieldDescription, FieldLabel } from '@ui-sdk/react/field'
import { guideHref } from '../../shared/routing/index.ts'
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

// Bringing a whole server back happens outside the panel (it may be the thing that's gone): the guide
// says how. Single site versions and mailboxes are restored on their own pages.
export function RestoreHint() {
  return (
    <p className="muted backup-fine">
      Single site versions and mailboxes come back from their own pages. To bring back the whole server, follow{' '}
      <a className="inline-link" href={guideHref('Backup-and-Restore', 'restore-from-a-backup-target')} target="_blank" rel="noreferrer noopener">
        the restore guide<span className="visually-hidden"> (opens in a new tab)</span>
      </a>
      .
    </p>
  )
}

function markAutofocus(element: HTMLElement | null) {
  element?.setAttribute('autofocus', '')
}

// What a place backs up. The panel settings are always part of it: they
// are shown ticked and can't be unticked. autoFocus puts the focus (and so
// the scroll position of the dialog) on the first part that can be chosen:
// the dialog focuses an element with the autofocus attribute when it opens,
// which React's autoFocus doesn't write, so the ref sets it.
export function PartsChoice({
  value,
  disabled,
  autoFocus,
  onChange,
}: {
  value: readonly BackupPart[]
  disabled?: boolean
  autoFocus?: boolean
  onChange: (parts: BackupPart[]) => void
}) {
  const first = ALL_PARTS.find((part) => part !== 'panel')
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
              autoFocus={autoFocus && part === first ? true : undefined}
              ref={autoFocus && part === first ? markAutofocus : undefined}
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
