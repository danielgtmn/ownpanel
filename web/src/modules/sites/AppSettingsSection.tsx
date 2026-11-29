import { Button } from '@ui-sdk/react/button'
import { Checkbox, CheckboxIndicator } from '@ui-sdk/react/checkbox'
import { DialogClose } from '@ui-sdk/react/dialog'
import { Field, FieldDescription, FieldLabel } from '@ui-sdk/react/field'
import { Input } from '@ui-sdk/react/input'
import { Select, SelectContent, SelectItem, SelectTrigger, SelectValue } from '@ui-sdk/react/select'
import { toast } from '@ui-sdk/react/toast'
import { useRef, useState, type FormEvent, type ReactNode } from 'react'
import { errorMessage } from '../../shared/api/index.ts'
import { useMutation, useQuery } from '../../shared/query/index.ts'
import { FormDialog, Section } from '../../shared/ui/index.ts'
import { saveAppSettings, saveAppVariables } from './api.ts'
import { getSiteSource } from './source.ts'
import {
  appSettingsInput,
  appVariableRows,
  checkAppVariables,
  dockerfileOptions,
  dockerfileText,
  portText,
  presetText,
  validatePort,
} from './appSettings.ts'
import {
  buildProposalKey,
  proposeBuildSettings,
  variablesInput,
  type BuildVariableInput,
  type VariableRow,
} from './builds.ts'
import { appPresets, DEFAULT_APP_SETTINGS, hasContent, validateAppSettings } from './releases.ts'
import type { AppSettings, Site } from './types.ts'

type Props = {
  site: Site
}

function Fact({ label, children }: { label: string; children: ReactNode }) {
  return (
    <div className="app-fact">
      <dt>{label}</dt>
      <dd>{children}</dd>
    </div>
  )
}

/** What a save restarts, said before it happens. */
function restartNote(site: Site): string | null {
  return hasContent(site)
    ? 'The app starts again with the change next to the one that runs now. Visitors move over once it answers; if it doesn’t, nothing changes.'
    : null
}

/** Where the list of Dockerfiles stands, said under the field; null once it is there. */
function DockerfileSearch({ site, open }: { site: Site; open: boolean }) {
  const linked = useLinkedSource(site) != null
  const found = useDockerfiles(site, open)
  if (!linked) return null
  if (found.isPending && open) return <p className="muted">Looking for Dockerfiles in the repository…</p>
  if (found.isError) {
    return (
      <div className="dockerfile-search">
        <p className="muted">Couldn’t look for Dockerfiles in the repository: {errorMessage(found.error)}</p>
        <Button onClick={() => void found.refetch()} disabled={found.isFetching}>
          Search again
        </Button>
      </div>
    )
  }
  return null
}

/** The repository the site is linked to, null if none (the site page loads this already). */
function useLinkedSource(site: Site) {
  const state = useQuery({ queryKey: ['sites', site.name, 'source'], queryFn: () => getSiteSource(site.name) })
  return state.data?.source ?? null
}

/**
 * The Dockerfiles in the newest commit of the linked branch; asked for only while the dialog is open and the site
 * is linked. Each lookup downloads the repository, so a found list is kept for a few minutes per repository, branch
 * and folder, and other changes in the panel don't ask again.
 */
function useDockerfiles(site: Site, open: boolean) {
  const source = useLinkedSource(site)
  return useQuery({
    // Another repository, branch or folder is another list.
    queryKey: [...buildProposalKey(site.name), source?.repository, source?.branch, source?.folder],
    queryFn: () => proposeBuildSettings(site.name),
    select: (proposal) => proposal.dockerfiles ?? [],
    enabled: open && source != null,
    staleTime: 5 * 60_000,
    meta: { slow: true, refreshAfterChanges: false },
  })
}

export function SettingsForm({ site, open, onSaved }: { site: Site; open: boolean; onSaved: () => void }) {
  const current: AppSettings = site.app ?? DEFAULT_APP_SETTINGS
  const [path, setPath] = useState(current.health_path)
  const [seconds, setSeconds] = useState(String(current.health_timeout_seconds))
  const [preset, setPreset] = useState(current.preset)
  const [dockerfile, setDockerfile] = useState(current.dockerfile ?? '')
  const found = useDockerfiles(site, open)
  const dockerfiles = dockerfileOptions(found.data, current.dockerfile)
  const [port, setPort] = useState(current.port ? String(current.port) : '')
  const [error, setError] = useState<string | null>(null)
  const [busy, setBusy] = useState(false)
  const saveSettings = useMutation({
    mutationFn: (settings: Omit<AppSettings, 'variables'>) => saveAppSettings(site.name, settings),
  })
  const portChanged = (Number(port) || 0) !== (current.port ?? 0)
  const note = portChanged ? restartNote(site) : null

  async function save(event: FormEvent<HTMLFormElement>) {
    event.preventDefault()
    const wait = Number(seconds)
    const problem = validateAppSettings(path, wait) ?? validatePort(port)
    if (problem) {
      setError(problem)
      return
    }
    setError(null)
    setBusy(true)
    try {
      await saveSettings.mutateAsync(appSettingsInput({ path, seconds: wait, preset, dockerfile, port }))
      onSaved()
    } catch (err) {
      setError(errorMessage(err))
      setBusy(false)
    }
  }

  const clear = () => setError(null)
  return (
    <form className="form" onSubmit={save} noValidate>
      <Field name="health_path">
        <FieldLabel>Address to check</FieldLabel>
        <Input
          value={path}
          autoComplete="off"
          autoCapitalize="none"
          spellCheck={false}
          placeholder="/"
          onValueChange={(value) => {
            setPath(value)
            clear()
          }}
        />
        <FieldDescription>The page that must answer before a version goes live, like / or /health.</FieldDescription>
      </Field>
      <Field name="health_timeout_seconds">
        <FieldLabel>Seconds to wait</FieldLabel>
        <Input
          value={seconds}
          inputMode="numeric"
          autoComplete="off"
          onValueChange={(value) => {
            setSeconds(value)
            clear()
          }}
        />
        <FieldDescription>How long a new version may take to answer, from 5 to 600 seconds.</FieldDescription>
      </Field>
      <Field name="port">
        <FieldLabel>Port</FieldLabel>
        <Input
          value={port}
          inputMode="numeric"
          autoComplete="off"
          placeholder="8080"
          onValueChange={(value) => {
            setPort(value)
            clear()
          }}
        />
        <FieldDescription>
          The port your app listens on; it is also given to the app as PORT. Leave empty to use the one your app
          declares.
        </FieldDescription>
      </Field>
      <Field name="dockerfile">
        <FieldLabel>Dockerfile</FieldLabel>
        <Select value={dockerfile} onValueChange={(value) => setDockerfile(value ?? '')}>
          <SelectTrigger>
            <SelectValue>{dockerfileText(dockerfile)}</SelectValue>
          </SelectTrigger>
          <SelectContent>
            <SelectItem value="">{dockerfileText('')}</SelectItem>
            {dockerfiles.map((path) => (
              <SelectItem key={path} value={path}>
                {path}
              </SelectItem>
            ))}
          </SelectContent>
        </Select>
        <FieldDescription>
          Automatic uses the Dockerfile in the site’s folder, else the one at the top of the repository. Paths in it
          start at the top of the repository.
        </FieldDescription>
        <DockerfileSearch site={site} open={open} />
      </Field>
      <Field name="preset">
        <FieldLabel>Kind of app</FieldLabel>
        <Select value={preset} onValueChange={(value) => setPreset(value ?? '')}>
          <SelectTrigger>
            <SelectValue>{presetText(preset)}</SelectValue>
          </SelectTrigger>
          <SelectContent>
            {appPresets.map((p) => (
              <SelectItem key={p.value || 'auto'} value={p.value}>
                {p.label}
              </SelectItem>
            ))}
          </SelectContent>
        </Select>
        <FieldDescription>Used only when the site is built without a Dockerfile.</FieldDescription>
      </Field>
      {note ? <p className="muted">{note}</p> : null}
      {error ? (
        <p className="form-error" role="alert">
          {error}
        </p>
      ) : null}
      <div className="form-actions">
        <DialogClose>Cancel</DialogClose>
        <Button type="submit" data-variant="solid" disabled={busy} pendingAnnouncement="Saving">
          {busy && note ? 'Starting…' : 'Save'}
        </Button>
      </div>
    </form>
  )
}

/** How an app site runs, starts new versions and is built: shown, changed in a dialog. */
export function AppSettingsSection({ site }: Props) {
  const current: AppSettings = site.app ?? DEFAULT_APP_SETTINGS
  const [editing, setEditing] = useState(false)
  return (
    <Section
      title="Starting new versions"
      description="A new version starts next to the live one. Visitors are moved to it only once it answers; if it doesn't, the live version stays."
      actions={
        <Button onClick={() => setEditing(true)}>
          Change<span className="visually-hidden"> how new versions start</span>
        </Button>
      }
    >
      <dl className="app-facts">
        <Fact label="Address to check">
          <code>{current.health_path}</code>
        </Fact>
        <Fact label="Seconds to wait">{current.health_timeout_seconds}</Fact>
        <Fact label="Port">{portText(current)}</Fact>
        <Fact label="Dockerfile">
          {current.dockerfile ? <code>{current.dockerfile}</code> : dockerfileText('')}
        </Fact>
        <Fact label="Kind of app">{presetText(current.preset)}</Fact>
      </dl>
      <FormDialog
        open={editing}
        onOpenChange={setEditing}
        title="Starting new versions"
        description={`How ${site.name} is checked when a version goes live, and where it listens.`}
      >
        <SettingsForm
          site={site}
          open={editing}
          onSaved={() => {
            setEditing(false)
            toast.success('App settings saved.')
          }}
        />
      </FormDialog>
    </Section>
  )
}

function VariablesForm({ site, onSaved }: { site: Site; onSaved: () => void }) {
  const [rows, setRows] = useState<VariableRow[]>(() => appVariableRows(site.app?.variables))
  const nextKey = useRef(rows.length)
  const [error, setError] = useState<string | null>(null)
  const [busy, setBusy] = useState(false)
  const saveVariables = useMutation({
    mutationFn: (variables: BuildVariableInput[]) => saveAppVariables(site.name, variables),
  })
  const note = restartNote(site)

  function change(key: number, patch: Partial<VariableRow>) {
    setRows((list) => list.map((row) => (row.key === key ? { ...row, ...patch } : row)))
    setError(null)
  }

  async function submit(event: FormEvent<HTMLFormElement>) {
    event.preventDefault()
    const problem = checkAppVariables(rows)
    if (problem) {
      setError(problem)
      return
    }
    setBusy(true)
    setError(null)
    try {
      await saveVariables.mutateAsync(variablesInput(rows))
      onSaved()
    } catch (e) {
      setError(errorMessage(e))
      setBusy(false)
    }
  }

  return (
    <form className="form" onSubmit={submit} noValidate>
      <fieldset className="build-variables">
        <legend>Variables</legend>
        <p className="muted">
          Secret values are kept encrypted, never shown again and hidden in the app’s output. Leave a secret value empty
          to keep it.
        </p>
        {rows.map((row) => (
          <div key={row.key} className="build-variable" role="group" aria-label={row.name || 'New variable'}>
            <Field name={`name-${row.key}`}>
              <FieldLabel>Name</FieldLabel>
              <Input
                value={row.name}
                autoComplete="off"
                autoCapitalize="characters"
                spellCheck={false}
                placeholder="API_KEY"
                onValueChange={(value) => change(row.key, { name: value.toUpperCase() })}
              />
            </Field>
            <Field name={`value-${row.key}`}>
              <FieldLabel>Value</FieldLabel>
              <Input
                value={row.value}
                type={row.secret ? 'password' : 'text'}
                autoComplete="off"
                spellCheck={false}
                placeholder={row.stored && row.secret ? 'Unchanged' : ''}
                onValueChange={(value) => change(row.key, { value })}
              />
            </Field>
            <Field className="build-variable-secret">
              <Checkbox
                checked={row.secret}
                disabled={row.stored && row.secret}
                onCheckedChange={(next) => change(row.key, { secret: next === true })}
              >
                <CheckboxIndicator />
              </Checkbox>
              <FieldLabel>Secret</FieldLabel>
            </Field>
            <Button
              onClick={() => {
                setRows((list) => list.filter((r) => r.key !== row.key))
                setError(null)
              }}
            >
              Remove
              <span className="visually-hidden"> {row.name || 'the new variable'}</span>
            </Button>
          </div>
        ))}
        <Button
          onClick={() => {
            const key = nextKey.current++
            setRows((list) => [...list, { key, name: '', value: '', secret: false, stored: false }])
          }}
        >
          Add variable
        </Button>
      </fieldset>
      {note ? <p className="muted">{note}</p> : null}
      {error ? (
        <p className="form-error" role="alert">
          {error}
        </p>
      ) : null}
      <div className="form-actions">
        <DialogClose>Cancel</DialogClose>
        <Button type="submit" data-variant="solid" disabled={busy} pendingAnnouncement="Saving">
          {busy && note ? 'Starting…' : 'Save'}
        </Button>
      </div>
    </form>
  )
}

/** What the running app gets from the server, like keys of other services: shown, changed in a dialog. */
export function AppVariablesSection({ site }: Props) {
  const [editing, setEditing] = useState(false)
  const variables = site.app?.variables ?? []
  return (
    <Section
      title="Variables of the running app"
      description="Values your app reads while it runs, like keys of other services or the address mail is sent from. Separate from the values its build gets."
      actions={
        <Button onClick={() => setEditing(true)}>
          Change
          <span className="visually-hidden"> variables of the running app</span>
        </Button>
      }
    >
      {site.app?.variables_unreadable ? (
        <p className="form-error" role="alert">
          The variables can’t be read any more, for example after the server’s key was replaced. Copies that run now keep running,
          but new versions, previews and other changes wait until you enter all variables again.
        </p>
      ) : variables.length === 0 ? (
        <p className="muted">No variables yet.</p>
      ) : (
        <dl className="app-facts">
          {variables.map((v) => (
            <Fact key={v.name} label={v.name}>
              {v.secret ? <span className="muted">Secret, hidden</span> : <code>{v.value}</code>}
            </Fact>
          ))}
        </dl>
      )}
      <FormDialog
        open={editing}
        onOpenChange={setEditing}
        title="Variables of the running app"
        description={`What ${site.name} gets while it runs. Variables left out are removed.`}
      >
        <VariablesForm
          site={site}
          onSaved={() => {
            setEditing(false)
            toast.success(hasContent(site) ? 'Saved. The app runs with the new variables.' : 'Variables saved.')
          }}
        />
      </FormDialog>
    </Section>
  )
}
