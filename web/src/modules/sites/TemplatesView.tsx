import { Button } from '@ui-sdk/react/button'
import { Field, FieldDescription, FieldError, FieldLabel } from '@ui-sdk/react/field'
import { Input } from '@ui-sdk/react/input'
import { Select, SelectContent, SelectItem, SelectTrigger, SelectValue } from '@ui-sdk/react/select'
import { toast } from '@ui-sdk/react/toast'
import { useState, type FormEvent } from 'react'
import { ApiError, errorMessage, isSavedButNotApplied } from '../../shared/api/index.ts'
import { ADD } from '../../shared/areas/index.ts'
import { usePageTitle } from '../../shared/hooks/index.ts'
import { useMutation, useQuery } from '../../shared/query/index.ts'
import { hrefFor, navigate, navigateTo } from '../../shared/routing/index.ts'
import {
  ArrowLeftIcon,
  EmptyState,
  ErrorState,
  ExternalIcon,
  LoadingState,
  PageHeader,
  PasswordField,
  Section,
} from '../../shared/ui/index.ts'
import { appsOffered, listSites } from './api.ts'
import {
  categoriesOf,
  categoryLabel,
  databaseNames,
  inputError,
  installTemplate,
  licenseLabel,
  listTemplates,
  readmeBlocks,
  readmeInline,
  templatesHref,
  templatesKey,
  type AppTemplate,
  type TemplateInput,
} from './templates.ts'
import { MAX_NAME_LENGTH, validateDomains, validateSiteName } from './validation.ts'

const ALL = 'all'

function useTemplates() {
  return useQuery({
    queryKey: templatesKey,
    queryFn: ({ signal }) => listTemplates(signal),
    staleTime: Infinity,
  })
}

/** `#/sites?templates=1` lists the templates; `#/sites?templates=<id>` sets one up. */
export function TemplatesView({ id }: { id: string }) {
  return id === '1' || id === '' ? <TemplateCatalog /> : <TemplateInstallPage id={id} />
}

const sitesLink = (
  <a className="inline-link" href={hrefFor('sites')}>
    <ArrowLeftIcon />
    All sites
  </a>
)

const catalogLink = (
  <a className="inline-link" href={templatesHref()}>
    <ArrowLeftIcon />
    All templates
  </a>
)

const TITLE = ADD.template

export function TemplateCatalog() {
  const templates = useTemplates()
  const [category, setCategory] = useState(ALL)
  usePageTitle(TITLE)
  const list = templates.data ?? []
  const categories = categoriesOf(list)
  const shown = category === ALL ? list : list.filter((t) => t.category === category)
  return (
    <>
      <PageHeader
        title={TITLE}
        description="Ready-made apps, set up in one step with everything they need. Afterwards they are sites like any other."
        back={sitesLink}
        actions={
          categories.length > 1 ? (
            <Select value={category} onValueChange={(value) => value && setCategory(value as string)}>
              <SelectTrigger aria-label="Category">
                <SelectValue>{category === ALL ? 'All categories' : categoryLabel(category)}</SelectValue>
              </SelectTrigger>
              <SelectContent>
                <SelectItem value={ALL}>All categories</SelectItem>
                {categories.map((c) => (
                  <SelectItem key={c} value={c}>
                    {categoryLabel(c)}
                  </SelectItem>
                ))}
              </SelectContent>
            </Select>
          ) : null
        }
      />
      {templates.status === 'pending' ? <LoadingState label="Loading the templates…" /> : null}
      {templates.status === 'error' ? (
        <ErrorState
          title="Couldn't load the templates"
          message={errorMessage(templates.error)}
          onRetry={() => templates.refetch()}
        />
      ) : null}
      {templates.status === 'success' && list.length === 0 ? (
        <EmptyState title="No templates" description="This version of the panel has no ready-made apps." />
      ) : null}
      {shown.length > 0 ? (
        <ul className="template-grid" aria-label="Templates">
          {shown.map((t) => (
            <li key={t.id}>
              <a className="template-card" href={templatesHref(t.id)}>
                <img className="template-icon" src={t.icon_url} alt="" width={40} height={40} />
                <span className="template-card-text">
                  <span className="template-name">{t.name}</span>
                  <span className="template-summary">{t.summary}</span>
                  <span className="template-meta">
                    {categoryLabel(t.category)} · {licenseLabel(t.license)}
                    {t.databases.length > 0 ? ' · with a database' : ''}
                  </span>
                </span>
              </a>
            </li>
          ))}
        </ul>
      ) : null}
    </>
  )
}

function TemplateInstallPage({ id }: { id: string }) {
  const templates = useTemplates()
  const sites = useQuery({ queryKey: ['sites'], queryFn: listSites })
  const template = templates.data?.find((t) => t.id === id)
  usePageTitle(template ? `Add ${template.name}` : TITLE)
  if (templates.status === 'pending') {
    return (
      <>
        <PageHeader title={TITLE} back={catalogLink} />
        <LoadingState label="Loading the template…" />
      </>
    )
  }
  if (templates.status === 'error') {
    return (
      <>
        <PageHeader title={TITLE} back={catalogLink} />
        <ErrorState
          title="Couldn't load the template"
          message={errorMessage(templates.error)}
          onRetry={() => templates.refetch()}
        />
      </>
    )
  }
  if (!template) {
    return (
      <>
        <PageHeader title={TITLE} back={catalogLink} />
        <EmptyState
          title="Template not found"
          description="There is no template with this name. Choose one from the list."
        />
      </>
    )
  }
  return <TemplateInstall template={template} takenNames={sites.data?.map((site) => site.name) ?? []} />
}

type Errors = {
  name?: string
  domain?: string
  form?: string
  inputs: Record<string, string | undefined>
}

export function TemplateInstall({ template, takenNames }: { template: AppTemplate; takenNames: string[] }) {
  const offer = useQuery({
    queryKey: ['apps-offered'],
    queryFn: () => appsOffered().catch(() => false),
  })
  const [name, setName] = useState(template.id)
  const [domain, setDomain] = useState('')
  const [values, setValues] = useState<Record<string, string>>(() =>
    Object.fromEntries(template.inputs.map((input) => [input.name, input.default ?? ''])),
  )
  const [errors, setErrors] = useState<Errors>({ inputs: {} })
  const [busy, setBusy] = useState(false)
  const install = useMutation({
    mutationFn: (body: { site: string; domain: string; inputs: Record<string, string> }) =>
      installTemplate(template.id, body),
  })
  const unavailable = offer.status === 'success' && !offer.data

  async function submit(event: FormEvent<HTMLFormElement>) {
    event.preventDefault()
    const next: Errors = { inputs: {} }
    const site = name.trim()
    next.name =
      validateSiteName(site) ?? (takenNames.includes(site) ? 'You already have a site with this name.' : undefined)
    const host = domain.trim().toLowerCase()
    if (host) next.domain = validateDomains([host]) ?? undefined
    else if (template.needs_domain) next.domain = `Enter the domain ${template.name} will be reached on.`
    for (const input of template.inputs) {
      const problem = inputError(input, values[input.name] ?? '')
      if (problem) next.inputs[input.name] = problem
    }
    if (next.name || next.domain || Object.values(next.inputs).some(Boolean)) {
      setErrors(next)
      return
    }
    setErrors({ inputs: {} })
    setBusy(true)
    try {
      await install.mutateAsync({ site, domain: host, inputs: values })
    } catch (error) {
      // Already being set up (an earlier attempt whose answer got lost): its page shows how far it got.
      if (error instanceof ApiError && error.code === 'installing') {
        navigate('sites', site)
        return
      }
      if (!isSavedButNotApplied(error)) {
        setErrors(routeError(errorMessage(error)))
        setBusy(false)
        return
      }
      toast.warning(errorMessage(error))
    }
    toast.success(`${template.name} is being set up. Its page shows how far it got.`)
    navigate('sites', site)
  }

  const dbNames = databaseNames(template, name.trim())
  return (
    <>
      <PageHeader
        title={`Add ${template.name}`}
        description={template.summary}
        back={catalogLink}
        meta={
          <span className="template-head-meta">
            <img className="template-icon" src={template.icon_url} alt="" width={32} height={32} />
            <span>
              {categoryLabel(template.category)} · License: {licenseLabel(template.license)} ·{' '}
              <a className="inline-link" href={template.website} target="_blank" rel="noreferrer noopener">
                Website
                <span className="visually-hidden"> (opens in a new tab)</span>
                <ExternalIcon />
              </a>
            </span>
          </span>
        }
      />
      <div className="template-install">
        <Section title="Set it up" description="Everything below can be changed later on the site's page.">
          <form className="form" onSubmit={submit} noValidate>
            <Field name="name" invalid={errors.name ? true : undefined}>
              <FieldLabel>Site name</FieldLabel>
              <Input
                value={name}
                maxLength={MAX_NAME_LENGTH}
                autoComplete="off"
                autoCapitalize="none"
                spellCheck={false}
                onValueChange={(value) => {
                  setName(value)
                  setErrors((e) => ({
                    ...e,
                    name: undefined,
                    form: undefined,
                  }))
                }}
              />
              <FieldDescription>Lowercase letters, numbers and hyphens. You can't change it later.</FieldDescription>
              {errors.name ? <FieldError match>{errors.name}</FieldError> : null}
            </Field>
            <Field name="domain" invalid={errors.domain ? true : undefined}>
              <FieldLabel>Domain{template.needs_domain ? '' : ' (optional)'}</FieldLabel>
              <Input
                value={domain}
                autoComplete="off"
                autoCapitalize="none"
                spellCheck={false}
                placeholder={`${template.id}.example.com`}
                onValueChange={(value) => {
                  setDomain(value)
                  setErrors((e) => ({
                    ...e,
                    domain: undefined,
                    form: undefined,
                  }))
                }}
              />
              <FieldDescription>
                {template.needs_domain
                  ? `${template.name} needs to know its own address. Point the domain at this server, now or later.`
                  : 'Where visitors reach it. You can add domains later.'}
              </FieldDescription>
              {errors.domain ? <FieldError match>{errors.domain}</FieldError> : null}
            </Field>
            {template.inputs.map((input) => (
              <TemplateInputField
                key={input.name}
                input={input}
                value={values[input.name] ?? ''}
                error={errors.inputs[input.name]}
                onValueChange={(value) => {
                  setValues((v) => ({ ...v, [input.name]: value }))
                  setErrors((e) => ({
                    ...e,
                    form: undefined,
                    inputs: { ...e.inputs, [input.name]: undefined },
                  }))
                }}
              />
            ))}
            <div className="template-creates">
              <p className="muted">This adds:</p>
              <ul>
                <li>
                  An app that runs {template.name}
                  {template.memory_mb ? ` with ${template.memory_mb} MB of memory` : ''}
                </li>
                {template.databases.map((db, i) => (
                  <li key={db.name}>
                    A database ({db.engine_label} {db.major})
                    {name.trim() ? (
                      <>
                        {' '}
                        named <code>{dbNames[i]}</code>
                      </>
                    ) : null}
                    , connected to the app
                  </li>
                ))}
              </ul>
            </div>
            {unavailable ? (
              <p className="form-error" role="alert">
                This server can't run apps right now.
              </p>
            ) : null}
            {errors.form ? (
              <p className="form-error" role="alert">
                {errors.form}
              </p>
            ) : null}
            <div className="form-actions">
              <Button type="button" disabled={busy} onClick={() => navigateTo(templatesHref())}>
                Cancel
              </Button>
              <Button type="submit" data-variant="solid" disabled={busy || unavailable}>
                {busy ? 'Setting up…' : `Add ${template.name}`}
              </Button>
            </div>
            {busy ? (
              <p className="muted" role="status">
                Setting up the app
                {template.databases.length > 0 ? ' and its database' : ''}. This can take a minute.
              </p>
            ) : null}
          </form>
        </Section>
        <Section title="About this app">
          <Readme text={template.readme} />
        </Section>
      </div>
    </>
  )
}

function routeError(message: string): Errors {
  const text = message.toLowerCase()
  if (text.includes('domain')) return { domain: message, inputs: {} }
  if (text.includes('name') && !text.includes('user name')) return { name: message, inputs: {} }
  return { form: message, inputs: {} }
}

function TemplateInputField({
  input,
  value,
  error,
  onValueChange,
}: {
  input: TemplateInput
  value: string
  error?: string
  onValueChange: (value: string) => void
}) {
  const label = input.required ? input.label : `${input.label} (optional)`
  if (input.kind === 'password') {
    return (
      <PasswordField
        name={input.name}
        label={label}
        value={value}
        onValueChange={onValueChange}
        autoComplete="new-password"
        description={input.help}
        error={error}
      />
    )
  }
  return (
    <Field name={input.name} invalid={error ? true : undefined}>
      <FieldLabel>{label}</FieldLabel>
      <Input
        value={value}
        type={input.kind === 'email' ? 'email' : 'text'}
        autoComplete="off"
        spellCheck={false}
        onValueChange={onValueChange}
      />
      {input.help ? <FieldDescription>{input.help}</FieldDescription> : null}
      {error ? <FieldError match>{error}</FieldError> : null}
    </Field>
  )
}

/** A template's notes: its headings, paragraphs, lists and inline marks, as text (nothing in it is run or loaded). */
function Readme({ text }: { text: string }) {
  return (
    <div className="template-readme">
      {readmeBlocks(text).map((block, i) => {
        if (block.kind === 'heading') return <h3 key={i}>{block.text}</h3>
        if (block.kind === 'paragraph') {
          return (
            <p key={i}>
              <Inline text={block.text} />
            </p>
          )
        }
        const List = block.ordered ? 'ol' : 'ul'
        return (
          <List key={i}>
            {block.items.map((item, j) => (
              <li key={j}>
                <Inline text={item} />
              </li>
            ))}
          </List>
        )
      })}
    </div>
  )
}

function Inline({ text }: { text: string }) {
  return (
    <>
      {readmeInline(text).map((part, i) => {
        if (part.kind === 'code') return <code key={i}>{part.text}</code>
        if (part.kind === 'strong') return <strong key={i}>{part.text}</strong>
        if (part.kind === 'em') return <em key={i}>{part.text}</em>
        return part.text
      })}
    </>
  )
}
