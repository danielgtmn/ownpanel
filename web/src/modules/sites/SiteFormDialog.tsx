import { Button } from '@ui-sdk/react/button'
import { Dialog, DialogBackdrop, DialogClose, DialogContent, DialogDescription, DialogTitle } from '@ui-sdk/react/dialog'
import { Field, FieldDescription, FieldError, FieldLabel } from '@ui-sdk/react/field'
import { Input } from '@ui-sdk/react/input'
import { Radio, RadioGroup, RadioIndicator } from '@ui-sdk/react/radio'
import { Textarea } from '@ui-sdk/react/textarea'
import { useState, type FormEvent } from 'react'
import { errorMessage } from '../../shared/api/index.ts'
import { validateImage } from './appImage.ts'
import { domainsToText, MAX_NAME_LENGTH, parseDomainInput, validateDomains, validateSiteName } from './validation.ts'

type SiteFormDialogProps = {
  open: boolean
  onOpenChange: (open: boolean) => void
  mode: 'create' | 'edit'
  initialName?: string
  initialDomains?: string[]
  takenNames?: string[]
  /** When creating: the site can also be an app (the server can run apps). */
  offerApps?: boolean
  /** image: the ready-made image a new app runs, '' when it is built from a repository. */
  onSubmit: (name: string, domains: string[], kind: SiteKind, image: string) => Promise<void>
  /** Leaves the dialog for the catalog of ready-made apps (offered with offerApps). */
  onChooseTemplate?: () => void
}

export type SiteKind = 'static' | 'app'

/** Where a new app comes from. */
type AppOrigin = 'repository' | 'image' | 'template'

type FormErrors = { name?: string; domains?: string; image?: string; form?: string }

function routeServerError(message: string, image: boolean): FormErrors {
  const text = message.toLowerCase()
  if (image && (text.includes('image') || text.includes('registry'))) return { image: message }
  if (text.includes('domain') || text.includes('host')) return { domains: message }
  if (text.includes('name')) return { name: message }
  return { form: message }
}

function SiteForm({
  mode,
  initialName = '',
  initialDomains = [],
  takenNames = [],
  offerApps = false,
  onSubmit,
  onChooseTemplate,
}: Omit<SiteFormDialogProps, 'open' | 'onOpenChange'>) {
  const [name, setName] = useState(initialName)
  const [kind, setKind] = useState<SiteKind>('static')
  const [origin, setOrigin] = useState<AppOrigin>('repository')
  const [image, setImage] = useState('')
  const [domainText, setDomainText] = useState(domainsToText(initialDomains))
  const [errors, setErrors] = useState<FormErrors>({})
  const [busy, setBusy] = useState(false)
  const creating = mode === 'create'

  // A template is set up on its own page, which asks for the name and domain.
  const toTemplates = creating && offerApps && kind === 'app' && origin === 'template' && onChooseTemplate != null

  async function submit(event: FormEvent<HTMLFormElement>) {
    event.preventDefault()
    if (toTemplates) {
      onChooseTemplate()
      return
    }
    const domains = parseDomainInput(domainText)
    const next: FormErrors = {}
    if (creating) {
      const nameError = validateSiteName(name)
      if (nameError) next.name = nameError
      else if (takenNames.includes(name.trim())) next.name = 'You already have a site with this name.'
    }
    const domainError = validateDomains(domains)
    if (domainError) next.domains = domainError
    const fromImage = creating && offerApps && kind === 'app' && origin === 'image'
    if (fromImage) {
      const imageError = validateImage(image)
      if (imageError) next.image = imageError
    }
    if (next.name || next.domains || next.image) {
      setErrors(next)
      return
    }
    setErrors({})
    setBusy(true)
    try {
      await onSubmit(name.trim(), domains, creating && offerApps ? kind : 'static', fromImage ? image.trim() : '')
    } catch (error) {
      setErrors(routeServerError(errorMessage(error), fromImage))
      setBusy(false)
    }
  }

  return (
    <form className="form" onSubmit={submit} noValidate>
      {creating && !toTemplates ? (
        <Field name="name" invalid={errors.name ? true : undefined}>
          <FieldLabel>Site name</FieldLabel>
          <Input
            value={name}
            maxLength={MAX_NAME_LENGTH}
            autoComplete="off"
            autoCapitalize="none"
            spellCheck={false}
            placeholder="my-site"
            onValueChange={(value) => {
              setName(value)
              setErrors((current) => ({ ...current, name: undefined, form: undefined }))
            }}
          />
          <FieldDescription>Lowercase letters, numbers and hyphens. You can't change it later.</FieldDescription>
          {errors.name ? <FieldError match>{errors.name}</FieldError> : null}
        </Field>
      ) : null}
      {creating && offerApps ? (
        <Field>
          <FieldLabel>What does it serve?</FieldLabel>
          <RadioGroup value={kind} onValueChange={(value) => value && setKind(value as SiteKind)}>
            <Field>
              <Radio value="static">
                <RadioIndicator />
              </Radio>
              <div className="choice-text">
                <FieldLabel>Pages and files</FieldLabel>
                <FieldDescription>Files you upload or build are sent to visitors as they are.</FieldDescription>
              </div>
            </Field>
            <Field>
              <Radio value="app">
                <RadioIndicator />
              </Radio>
              <div className="choice-text">
                <FieldLabel>An app</FieldLabel>
                <FieldDescription>
                  A program that keeps running and answers every visit, built from your source or ready-made. New
                  versions go live only once they answer.
                </FieldDescription>
              </div>
            </Field>
          </RadioGroup>
          <FieldDescription>You can change this later in the site's settings.</FieldDescription>
        </Field>
      ) : null}
      {creating && offerApps && kind === 'app' ? (
        <Field>
          <FieldLabel>Where does the app come from?</FieldLabel>
          <RadioGroup value={origin} onValueChange={(value) => value && setOrigin(value as AppOrigin)}>
            <Field>
              <Radio value="repository">
                <RadioIndicator />
              </Radio>
              <div className="choice-text">
                <FieldLabel>From a repository</FieldLabel>
                <FieldDescription>Built on this server from your code. You link the repository next.</FieldDescription>
              </div>
            </Field>
            <Field>
              <Radio value="image">
                <RadioIndicator />
              </Radio>
              <div className="choice-text">
                <FieldLabel>From a ready-made image</FieldLabel>
                <FieldDescription>
                  An app someone else publishes, like a web server or a tool you host yourself. It is fetched and
                  started as it is.
                </FieldDescription>
              </div>
            </Field>
            {onChooseTemplate ? (
              <Field>
                <Radio value="template">
                  <RadioIndicator />
                </Radio>
                <div className="choice-text">
                  <FieldLabel>From a template</FieldLabel>
                  <FieldDescription>
                    A ready-made app like web analytics or a feed reader, set up with everything it needs in one step.
                  </FieldDescription>
                </div>
              </Field>
            ) : null}
          </RadioGroup>
        </Field>
      ) : null}
      {creating && offerApps && kind === 'app' && origin === 'image' ? (
        <Field name="image" invalid={errors.image ? true : undefined}>
          <FieldLabel>Image</FieldLabel>
          <Input
            value={image}
            autoComplete="off"
            autoCapitalize="none"
            spellCheck={false}
            placeholder="nginx:1.27"
            onValueChange={(value) => {
              setImage(value)
              setErrors((current) => ({ ...current, image: undefined, form: undefined }))
            }}
          />
          <FieldDescription>
            The name of a public image with its tag, like nginx:1.27 or ghcr.io/acme/app:1.2. Every new build fetches
            the tag again.
          </FieldDescription>
          {errors.image ? <FieldError match>{errors.image}</FieldError> : null}
        </Field>
      ) : null}
      {toTemplates ? null : (
        <Field name="domains" invalid={errors.domains ? true : undefined}>
          <FieldLabel>Domains</FieldLabel>
          <Textarea
            value={domainText}
            rows={4}
            autoComplete="off"
            autoCapitalize="none"
            spellCheck={false}
            placeholder={'example.com\nwww.example.com'}
            onValueChange={(value) => {
              setDomainText(value)
              setErrors((current) => ({ ...current, domains: undefined, form: undefined }))
            }}
          />
          <FieldDescription>One domain per line. Leave empty to add them later.</FieldDescription>
          {errors.domains ? <FieldError match>{errors.domains}</FieldError> : null}
        </Field>
      )}
      {errors.form ? (
        <p className="form-error" role="alert">
          {errors.form}
        </p>
      ) : null}
      <div className="form-actions">
        <DialogClose disabled={busy}>Cancel</DialogClose>
        <Button type="submit" data-variant="solid" disabled={busy}>
          {toTemplates ? 'Choose a template' : busy ? 'Saving…' : creating ? 'Add site' : 'Save domains'}
        </Button>
      </div>
    </form>
  )
}

export function SiteFormDialog({ open, onOpenChange, ...formProps }: SiteFormDialogProps) {
  const [session, setSession] = useState(0)
  const [wasOpen, setWasOpen] = useState(open)
  if (open !== wasOpen) {
    setWasOpen(open)
    if (open) setSession((count) => count + 1)
  }
  const creating = formProps.mode === 'create'

  return (
    <Dialog open={open} onOpenChange={(next) => onOpenChange(next)}>
      <DialogBackdrop />
      <DialogContent>
        <div className="dialog-head">
          <DialogTitle>{creating ? 'Add site' : 'Change domains'}</DialogTitle>
          <DialogDescription>
            {creating
              ? 'Give your site a name and the domains visitors will use to reach it.'
              : 'Visitors can reach this site on these domains.'}
          </DialogDescription>
        </div>
        <SiteForm key={session} {...formProps} />
      </DialogContent>
    </Dialog>
  )
}
