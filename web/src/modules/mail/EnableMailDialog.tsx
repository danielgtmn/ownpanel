import { Button } from '@ui-sdk/react/button'
import { DialogClose } from '@ui-sdk/react/dialog'
import { Field, FieldDescription, FieldError, FieldLabel } from '@ui-sdk/react/field'
import { Input } from '@ui-sdk/react/input'
import { Select, SelectContent, SelectItem, SelectSeparator, SelectTrigger, SelectValue } from '@ui-sdk/react/select'
import { useState, type FormEvent } from 'react'
import { errorMessage } from '../../shared/api/index.ts'
import { useQuery } from '../../shared/query/index.ts'
import { connectAccountHref, newRedirectHref, newSiteHref } from '../../shared/routing/index.ts'
import { FormDialog, LoadingState } from '../../shared/ui/index.ts'
import { listDomainSources } from './api.ts'
import { mailKeys } from './queries.ts'
import { mailDomainChoices, validateMailDomain } from './rules.ts'

// The choice that shows a field for any other domain (administrators only).
const OTHER = '*other'

type FormProps = {
  initial: string
  choices: string[]
  // Any domain may be typed in, not only one of the choices.
  freeText: boolean
  // Says which other domains may be typed in.
  otherHint?: string
  onSubmit: (domain: string) => Promise<void>
}

function EnableMailForm({ initial, choices, freeText, otherHint, onSubmit }: FormProps) {
  const list = initial && !choices.includes(initial) && !freeText ? [initial, ...choices] : choices
  const [choice, setChoice] = useState(() => {
    if (initial) return list.includes(initial) ? initial : OTHER
    return list[0] ?? OTHER
  })
  const [typed, setTyped] = useState(initial && !list.includes(initial) ? initial : '')
  const [error, setError] = useState<string | null>(null)
  const [busy, setBusy] = useState(false)
  const typing = choice === OTHER
  const domain = typing ? typed : choice

  async function submit(event: FormEvent<HTMLFormElement>) {
    event.preventDefault()
    const problem = validateMailDomain(domain)
    if (problem) {
      setError(problem)
      return
    }
    setBusy(true)
    setError(null)
    try {
      await onSubmit(domain.trim().toLowerCase().replace(/\.$/, ''))
    } catch (failure) {
      setError(errorMessage(failure))
      setBusy(false)
    }
  }

  const example = `info@${domain.trim() || 'example.com'}`

  return (
    <form className="form" onSubmit={submit} noValidate>
      {list.length > 0 ? (
        <Field name="choice" invalid={error && !typing ? true : undefined}>
          <FieldLabel>Domain</FieldLabel>
          <Select
            value={choice}
            onValueChange={(value) => {
              if (!value) return
              setChoice(value)
              setError(null)
            }}
          >
            <SelectTrigger>
              <SelectValue />
            </SelectTrigger>
            <SelectContent>
              {list.map((name) => (
                <SelectItem key={name} value={name}>
                  {name}
                </SelectItem>
              ))}
              {freeText ? (
                <>
                  <SelectSeparator />
                  <SelectItem value={OTHER}>Another domain</SelectItem>
                </>
              ) : null}
            </SelectContent>
          </Select>
          {typing ? null : <FieldDescription>Addresses end in @ this domain, for example {example}.</FieldDescription>}
          {error && !typing ? <FieldError match>{error}</FieldError> : null}
        </Field>
      ) : null}
      {typing ? (
        <Field name="domain" invalid={error ? true : undefined}>
          <FieldLabel>{list.length > 0 ? 'Other domain' : 'Domain'}</FieldLabel>
          <Input
            value={typed}
            placeholder="example.com"
            autoComplete="off"
            autoCapitalize="none"
            spellCheck={false}
            autoFocus
            onValueChange={(value) => {
              setTyped(value)
              setError(null)
            }}
          />
          <FieldDescription>
            Addresses end in @ this domain, for example {example}.{otherHint ? ` ${otherHint}` : ''}
          </FieldDescription>
          {error ? <FieldError match>{error}</FieldError> : null}
        </Field>
      ) : null}
      <div className="form-actions">
        <DialogClose disabled={busy}>Cancel</DialogClose>
        <Button type="submit" data-variant="solid" disabled={busy}>
          {busy ? 'Turning on…' : 'Turn on e-mail'}
        </Button>
      </div>
    </form>
  )
}

function NoDomains() {
  return (
    <div className="form">
      <p>None of your domains can have e-mail yet. E-mail works for the domain of a site or redirect, or one in a connected DNS account.</p>
      <p className="mail-enable-links">
        <a href={newSiteHref()}>Create a site</a>
        <a href={newRedirectHref()}>Add a redirect</a>
        <a href={connectAccountHref()}>Connect a DNS account</a>
      </p>
      <div className="form-actions">
        <DialogClose>Close</DialogClose>
      </div>
    </div>
  )
}

export function EnableMailContent({ initial, isAdmin, onSubmit }: { initial: string; isAdmin: boolean; onSubmit: Props['onSubmit'] }) {
  const sources = useQuery({ queryKey: mailKeys.domainSources, queryFn: listDomainSources })
  if (sources.status === 'pending') return <LoadingState label="Loading your domains…" />
  // Without the list, any domain can be typed in; the server says whether it may be used.
  const choices = sources.status === 'success' ? mailDomainChoices(sources.data) : []
  // A member with a DNS connection may also use a name below one of its domains, like lists.example.org.
  const freeText = isAdmin || sources.status === 'error' || (sources.status === 'success' && sources.data.connected)
  if (choices.length === 0 && !freeText && !initial) return <NoDomains />
  return (
    <EnableMailForm
      initial={initial}
      choices={choices}
      freeText={freeText}
      otherHint={isAdmin ? undefined : 'It has to be one of your domains or a name below one, like lists.example.org.'}
      onSubmit={onSubmit}
    />
  )
}


type Props = {
  open: boolean
  onOpenChange: (open: boolean) => void
  initialDomain?: string
  isAdmin: boolean
  onSubmit: (domain: string) => Promise<void>
}

export function EnableMailDialog({ open, onOpenChange, initialDomain, isAdmin, onSubmit }: Props) {
  return (
    <FormDialog
      open={open}
      onOpenChange={onOpenChange}
      title="Turn on e-mail"
      description="Mailboxes and forwarding for a domain. Mail arrives once the domain's mail records point here."
    >
      <EnableMailContent initial={initialDomain ?? ''} isAdmin={isAdmin} onSubmit={onSubmit} />
    </FormDialog>
  )
}
