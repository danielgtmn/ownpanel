import { Button } from '@ui-sdk/react/button'
import { DialogClose } from '@ui-sdk/react/dialog'
import { Field, FieldDescription, FieldError, FieldLabel } from '@ui-sdk/react/field'
import { Input } from '@ui-sdk/react/input'
import { Select, SelectContent, SelectItem, SelectTrigger, SelectValue } from '@ui-sdk/react/select'
import { useId, useState, type FormEvent, type KeyboardEvent } from 'react'
import { FormDialog, StatusBadge } from '../shared/ui/index.ts'
import { accountErrorMessage, isSessionEnded, type Collection, type CollectionShare, type Person, type ShareAccess } from './api.ts'
import {
  ACCESS_LABEL,
  ACCESSES,
  addShareError,
  NOT_IN_EFFECT_HINT,
  shareName,
  suggestions,
  whatText,
} from './collectionShares.ts'

export type ShareInput = { address: string; access: ShareAccess }

// Who a calendar or address book is shared with: the whole list is edited here and saved at once.
export function CollectionShareDialog({
  open,
  own,
  collection,
  people,
  onOpenChange,
  onSubmit,
}: {
  open: boolean
  own: string
  // Kept while the dialog closes.
  collection: Collection | null
  people: readonly Person[]
  onOpenChange: (open: boolean) => void
  onSubmit: (collection: Collection, shares: ShareInput[]) => Promise<void>
}) {
  const what = collection ? whatText(collection.kind) : 'calendar'
  const program = collection?.kind === 'addressbook' ? 'contacts program' : 'calendar program'
  return (
    <FormDialog
      open={open}
      onOpenChange={onOpenChange}
      title={collection ? `Share ${collection.display_name}` : 'Share'}
      description={`People of your organisation see this ${what} in their ${program} next to their own, with their own sign-in.`}
    >
      {collection ? <CollectionShareForm own={own} collection={collection} people={people} onSubmit={onSubmit} /> : null}
    </FormDialog>
  )
}

function AccessSelect({
  value,
  label,
  disabled,
  onChange,
}: {
  value: ShareAccess
  label: string
  disabled?: boolean
  onChange: (access: ShareAccess) => void
}) {
  return (
    <Field className="share-access" disabled={disabled}>
      <FieldLabel className="visually-hidden">{label}</FieldLabel>
      <Select value={value} disabled={disabled} onValueChange={(next) => next && onChange(next as ShareAccess)}>
        <SelectTrigger>
          <SelectValue />
        </SelectTrigger>
        <SelectContent>
          {ACCESSES.map((access) => (
            <SelectItem key={access} value={access}>
              {ACCESS_LABEL[access]}
            </SelectItem>
          ))}
        </SelectContent>
      </Select>
    </Field>
  )
}

export function CollectionShareForm({
  own,
  collection,
  people,
  onSubmit,
}: {
  own: string
  collection: Collection
  people: readonly Person[]
  onSubmit: (collection: Collection, shares: ShareInput[]) => Promise<void>
}) {
  const [list, setList] = useState<CollectionShare[]>(collection.shares)
  const [address, setAddress] = useState('')
  const [access, setAccess] = useState<ShareAccess>('read')
  const [addError, setAddError] = useState<string | undefined>()
  const [formError, setFormError] = useState<string | undefined>()
  const [busy, setBusy] = useState(false)
  const listId = useId()
  const domain = own.slice(own.indexOf('@') + 1)
  const offered = suggestions(people, own, list)

  // Adds the typed address to the list; the list with it, or null when it can't be added.
  function add(): CollectionShare[] | null {
    const problem = addShareError(address, own, list)
    if (problem) {
      setAddError(problem)
      return null
    }
    const key = address.trim().toLowerCase()
    const person = people.find((p) => p.address.toLowerCase() === key)
    const next = [...list, { address: key, display_name: person?.display_name ?? '', access, active: true }]
    setList(next)
    setAddress('')
    setAccess('read')
    setAddError(undefined)
    setFormError(undefined)
    return next
  }

  function addOnEnter(event: KeyboardEvent<HTMLInputElement>) {
    if (event.key !== 'Enter') return
    event.preventDefault()
    add()
  }

  async function submit(event: FormEvent<HTMLFormElement>) {
    event.preventDefault()
    // An address typed but not added yet is added with the save.
    let shares = list
    if (address.trim()) {
      const next = add()
      if (!next) return
      shares = next
    }
    setBusy(true)
    try {
      await onSubmit(
        collection,
        shares.filter((share) => share.address).map((share) => ({ address: share.address, access: share.access })),
      )
    } catch (error) {
      if (!isSessionEnded(error)) {
        setFormError(accountErrorMessage(error))
        setBusy(false)
      }
    }
  }

  return (
    <form className="form" onSubmit={submit} noValidate>
      {list.length === 0 ? (
        <p className="muted share-empty">Not shared yet. Only you see it.</p>
      ) : (
        <ul className="share-list" aria-label="People it is shared with">
          {list.map((share, index) => (
            <li className="share-row" key={share.address || `removed-${index}`}>
              <div className="share-person">
                <span className="share-person-name">{shareName(share)}</span>
                {share.active ? null : (
                  <span className="share-inactive">
                    <StatusBadge tone="warning">Not in effect</StatusBadge>
                    <span className="muted">{NOT_IN_EFFECT_HINT}</span>
                  </span>
                )}
              </div>
              <AccessSelect
                value={share.access}
                label={`What ${share.address || 'this mailbox'} may do`}
                disabled={busy || !share.address}
                onChange={(next) => setList((current) => current.map((s, i) => (i === index ? { ...s, access: next } : s)))}
              />
              <Button
                data-variant="destructive"
                disabled={busy}
                onClick={() => setList((current) => current.filter((_, i) => i !== index))}
              >
                Remove<span className="visually-hidden"> {share.address || 'the removed mailbox'}</span>
              </Button>
            </li>
          ))}
        </ul>
      )}
      <div className="share-add">
        <Field name="address" className="share-add-address" invalid={addError ? true : undefined} disabled={busy}>
          <FieldLabel>Add someone</FieldLabel>
          <Input
            value={address}
            type="email"
            list={listId}
            placeholder={`anna@${domain}`}
            autoComplete="off"
            autoCapitalize="none"
            spellCheck={false}
            onKeyDown={addOnEnter}
            onValueChange={(value) => {
              setAddress(value)
              setAddError(undefined)
              setFormError(undefined)
            }}
          />
          <datalist id={listId}>
            {offered.map((person) => (
              <option key={person.address} value={person.address}>
                {person.display_name || person.address}
              </option>
            ))}
          </datalist>
          <FieldDescription>Someone with a mailbox in your organisation.</FieldDescription>
          {addError ? <FieldError match>{addError}</FieldError> : null}
        </Field>
        <AccessSelect value={access} label="What they may do" disabled={busy} onChange={setAccess} />
        <Button disabled={busy} onClick={() => add()}>
          Add
        </Button>
      </div>
      {formError ? (
        <p className="form-error" role="alert">
          {formError}
        </p>
      ) : null}
      <div className="form-actions">
        <DialogClose disabled={busy}>Cancel</DialogClose>
        <Button type="submit" data-variant="solid" disabled={busy}>
          {busy ? 'Saving…' : 'Save'}
        </Button>
      </div>
    </form>
  )
}
