import { Button } from '@ui-sdk/react/button'
import { Collapsible, CollapsiblePanel, CollapsibleTrigger } from '@ui-sdk/react/collapsible'
import { DialogClose } from '@ui-sdk/react/dialog'
import { Field, FieldDescription, FieldError, FieldLabel } from '@ui-sdk/react/field'
import { Input } from '@ui-sdk/react/input'
import { Radio, RadioGroup, RadioIndicator } from '@ui-sdk/react/radio'
import { Switch, SwitchThumb } from '@ui-sdk/react/switch'
import { Textarea } from '@ui-sdk/react/textarea'
import { useState, type FormEvent, type ReactNode } from 'react'
import { errorMessage } from '../../shared/api/index.ts'
import { useMutation } from '../../shared/query/index.ts'
import { CopyIcon, FormDialog, PasswordField, StatusBadge, copyText } from '../../shared/ui/index.ts'
import {
  testSettings,
  testTarget,
  type BackupPart,
  type BackupTarget,
  type TargetSettings,
  type TestResult,
} from './api.ts'
import { PartsChoice } from './PartsChoice.tsx'
import {
  draftFromTarget,
  emptyDraft,
  explainError,
  hasErrors,
  PROVIDERS,
  settingsFromDraft,
  storageBoxHost,
  mayClose,
  initialParts,
  validateDraft,
  type Draft,
  type DraftErrors,
  type Provider,
} from './rules.ts'

type TextFieldProps = {
  name: keyof Draft
  label: string
  value: string
  error?: string
  description?: ReactNode
  placeholder?: string
  inputMode?: 'numeric'
  autoFocus?: boolean
  onChange: (value: string) => void
}

function TextField({ name, label, value, error, description, placeholder, inputMode, autoFocus, onChange }: TextFieldProps) {
  return (
    <Field name={name} invalid={error ? true : undefined}>
      <FieldLabel>{label}</FieldLabel>
      <Input
        value={value}
        autoComplete="off"
        spellCheck={false}
        placeholder={placeholder}
        inputMode={inputMode}
        autoFocus={autoFocus}
        onValueChange={onChange}
      />
      {description ? <FieldDescription>{description}</FieldDescription> : null}
      {error ? <FieldError match>{error}</FieldError> : null}
    </Field>
  )
}

function TestOutcome({ result }: { result: TestResult }) {
  if (!result.ok) {
    return (
      <div className="backup-test" data-tone="warning" role="status">
        <StatusBadge tone="warning">Couldn't connect</StatusBadge>
        <p>{explainError(result.error ?? '')}</p>
      </div>
    )
  }
  if (result.state === 'other') {
    return (
      <div className="backup-test" data-tone="warning" role="status">
        <StatusBadge tone="warning">Connected, but already in use</StatusBadge>
        <p>
          This place holds backups that belong to another server or an older setup. Choose another folder (or another
          bucket or folder in the bucket), so nothing gets mixed up.
        </p>
      </div>
    )
  }
  return (
    <div className="backup-test" data-tone="positive" role="status">
      <StatusBadge tone="positive">Connected</StatusBadge>
      <p>
        {result.state === 'ours'
          ? 'Backups of this server are already there. New backups will be added to them.'
          : 'Everything works. The first backup can go here.'}
      </p>
    </div>
  )
}

function FormError({ message }: { message: string }) {
  return (
    <p className="form-error" role="alert">
      {explainError(message)}
    </p>
  )
}

function HostKeyHelp({ draft }: { draft: Draft }) {
  const host = draft.provider === 'storagebox' ? storageBoxHost(draft.user) : draft.host.trim() || 'server.example.com'
  const port = draft.port.trim() || (draft.provider === 'storagebox' ? '23' : '22')
  const command = `ssh-keyscan -p ${port} ${host}`
  return (
    <div className="backup-help">
      <p>
        These lines let the panel make sure it talks to your storage and not to someone pretending to be it. On your
        own computer, open a terminal, run this and paste everything it prints, the whole lines (each names the server,
        then a kind like ssh-ed25519 and a long code):
      </p>
      <div className="backup-command">
        <code>{command}</code>
        <Button data-variant="ghost" aria-label="Copy the command" onClick={() => void copyText(command)}>
          <CopyIcon />
        </Button>
      </div>
      {draft.provider === 'storagebox' ? (
        <p className="muted">
          Compare them with the keys Hetzner lists in its Storage Box documentation before you trust them.
        </p>
      ) : (
        <p className="muted">If you can, compare them with what the provider or the server itself shows.</p>
      )}
    </div>
  )
}

function ServerFields({ draft, errors, editing, change }: FieldsProps) {
  const box = draft.provider === 'storagebox'
  const keyStored = editing && draft.auth === 'key'
  return (
    <>
      {box ? (
        <p className="notice">
          In the Hetzner Console, open the Storage Box and turn on SSH support. Create a folder for the backups, for
          example with a file manager that can connect to it, or use a sub-account that only sees one folder.
        </p>
      ) : null}
      <div className="backup-row">
        <TextField
          name="user"
          label="User name"
          value={draft.user}
          error={errors.user}
          placeholder={box ? 'u12345' : 'backup'}
          description={box ? 'Shown on the Storage Box page, like u12345 (or u12345-sub1 for a sub-account).' : undefined}
          onChange={(user) => change(box && (!draft.host || draft.host === storageBoxHost(draft.user)) ? { user, host: storageBoxHost(user) } : { user })}
        />
      </div>
      <div className="backup-row backup-row-host">
        <TextField
          name="host"
          label="Server"
          value={draft.host}
          error={errors.host}
          placeholder={box ? 'u12345.your-storagebox.de' : 'backup.example.com'}
          description={box ? 'Your user name followed by .your-storagebox.de.' : undefined}
          onChange={(host) => change({ host })}
        />
        <TextField
          name="port"
          label="Port"
          value={draft.port}
          error={errors.port}
          inputMode="numeric"
          description={box ? 'Always 23 for a Storage Box.' : undefined}
          onChange={(port) => change({ port })}
        />
      </div>
      <RadioGroup aria-label="How the panel signs in" value={draft.auth} onValueChange={(value) => value && change({ auth: value as Draft['auth'] })}>
        <Field>
          <Radio value="password">
            <RadioIndicator />
          </Radio>
          <div className="choice-text">
            <FieldLabel>Sign in with a password</FieldLabel>
          </div>
        </Field>
        <Field>
          <Radio value="key">
            <RadioIndicator />
          </Radio>
          <div className="choice-text">
            <FieldLabel>Sign in with a key</FieldLabel>
            <FieldDescription>For when you added a key to the storage instead of using its password.</FieldDescription>
          </div>
        </Field>
      </RadioGroup>
      {draft.auth === 'password' ? (
        <PasswordField
          name="password"
          label="Password"
          value={draft.password}
          autoComplete="new-password"
          error={errors.password}
          description={editing ? 'Leave empty to keep the saved password.' : 'Stored encrypted on this server and never shown again.'}
          onValueChange={(password) => change({ password })}
        />
      ) : (
        <>
          <Field name="privateKey" invalid={errors.privateKey ? true : undefined}>
            <FieldLabel>Private key</FieldLabel>
            <Textarea
              className="backup-mono"
              value={draft.privateKey}
              rows={4}
              spellCheck={false}
              autoComplete="off"
              placeholder={'-----BEGIN OPENSSH PRIVATE KEY-----\n…\n-----END OPENSSH PRIVATE KEY-----'}
              onValueChange={(privateKey) => change({ privateKey })}
            />
            <FieldDescription>
              {keyStored ? 'Leave empty to keep the saved key. ' : ''}The private half of the key whose public half you
              added to the storage. Stored encrypted on this server and never shown again.
            </FieldDescription>
            {errors.privateKey ? <FieldError match>{errors.privateKey}</FieldError> : null}
          </Field>
          <PasswordField
            name="passphrase"
            label="Key password (if it has one)"
            value={draft.passphrase}
            autoComplete="new-password"
            onValueChange={(passphrase) => change({ passphrase })}
          />
        </>
      )}
      <Field name="hostKeys" invalid={errors.hostKeys ? true : undefined}>
        <FieldLabel>Lines that identify the server</FieldLabel>
        <Textarea
          className="backup-mono"
          value={draft.hostKeys}
          rows={3}
          spellCheck={false}
          autoComplete="off"
          placeholder="[u12345.your-storagebox.de]:23 ssh-ed25519 AAAAC3Nza…"
          onValueChange={(hostKeys) => change({ hostKeys })}
        />
        {errors.hostKeys ? <FieldError match>{errors.hostKeys}</FieldError> : null}
      </Field>
      <HostKeyHelp draft={draft} />
      <TextField
        name="folder"
        label="Folder"
        value={draft.folder}
        error={errors.folder}
        placeholder="ownpanel"
        description="Optional. A folder that already exists, relative to where you land after signing in. Empty: right there."
        onChange={(folder) => change({ folder })}
      />
    </>
  )
}

const S3_EXAMPLES: [string, string, string][] = [
  ['Amazon S3', 'leave empty', 'the bucket’s region, like eu-central-1'],
  ['Hetzner Object Storage', 'https://fsn1.your-objectstorage.com', 'fsn1 (or nbg1, hel1, as in the address)'],
  ['Backblaze B2', 'https://s3.eu-central-003.backblazeb2.com', 'eu-central-003'],
  ['MinIO', 'its address', 'as set up, often us-east-1'],
]

function CloudFields({ draft, errors, editing, change }: FieldsProps) {
  return (
    <>
      <p className="notice">
        Create a bucket for the backups first, and an access key that may read, write, list and delete in it. Don't
        turn on rules that delete or lock old files on their own: the panel removes old backups itself.
      </p>
      <TextField
        name="endpoint"
        label="Storage address"
        value={draft.endpoint}
        error={errors.endpoint}
        placeholder="https://fsn1.your-objectstorage.com"
        description="Leave empty for Amazon S3. Other providers show it next to the bucket."
        onChange={(endpoint) => change({ endpoint })}
      />
      <div className="backup-row">
        <TextField
          name="region"
          label="Region"
          value={draft.region}
          error={errors.region}
          placeholder="eu-central-1"
          onChange={(region) => change({ region })}
        />
        <TextField name="bucket" label="Bucket" value={draft.bucket} error={errors.bucket} placeholder="my-backups" onChange={(bucket) => change({ bucket })} />
      </div>
      <Collapsible className="backup-examples">
        <CollapsibleTrigger>Examples for common providers</CollapsibleTrigger>
        <CollapsiblePanel>
          <dl className="backup-example-list">
            {S3_EXAMPLES.map(([provider, address, region]) => (
              <div key={provider}>
                <dt>{provider}</dt>
                <dd>
                  Address: <code>{address}</code>
                  <br />
                  Region: <code>{region}</code>
                </dd>
              </div>
            ))}
          </dl>
        </CollapsiblePanel>
      </Collapsible>
      <TextField
        name="prefix"
        label="Folder in the bucket"
        value={draft.prefix}
        error={errors.prefix}
        placeholder="server1"
        description="Optional. Lets several servers share one bucket."
        onChange={(prefix) => change({ prefix })}
      />
      <TextField
        name="accessKeyId"
        label="Access key"
        value={draft.accessKeyId}
        error={errors.accessKeyId}
        onChange={(accessKeyId) => change({ accessKeyId })}
      />
      <PasswordField
        name="secretAccessKey"
        label="Secret key"
        value={draft.secretAccessKey}
        autoComplete="new-password"
        error={errors.secretAccessKey}
        description={editing ? 'Leave empty to keep the saved secret key.' : 'Stored encrypted on this server and never shown again.'}
        onValueChange={(secretAccessKey) => change({ secretAccessKey })}
      />
      <Field className="backup-switch">
        <Switch checked={draft.pathStyle} onCheckedChange={(next) => change({ pathStyle: next === true })}>
          <SwitchThumb />
        </Switch>
        <div className="choice-text">
          <FieldLabel>Put the bucket name after the address</FieldLabel>
          <FieldDescription>Needed for MinIO and for bucket names with dots.</FieldDescription>
        </div>
      </Field>
    </>
  )
}

type FieldsProps = {
  draft: Draft
  errors: DraftErrors
  editing: boolean
  change: (patch: Partial<Draft>) => void
}

export type SaveRequest = {
  name: string
  settings: ReturnType<typeof settingsFromDraft>
  settingsChanged: boolean
  parts: BackupPart[]
}

type FormProps = {
  target: BackupTarget | null
  /** Opened to choose what is backed up: starts there. */
  atParts: boolean
  onSubmit: (request: SaveRequest) => Promise<void>
  onSavingChange: (saving: boolean) => void
}

function secretsEntered(draft: Draft): boolean {
  return draft.provider === 's3' ? draft.secretAccessKey !== '' : draft.password !== '' || draft.privateKey.trim() !== ''
}

function TargetForm({ target, atParts, onSubmit, onSavingChange }: FormProps) {
  const editing = target !== null
  const stored = target ? (target.credentials_set ?? []) : null
  const [initial] = useState(() => (target ? draftFromTarget(target) : emptyDraft()))
  const [draft, setDraft] = useState<Draft>(initial)
  const [parts, setParts] = useState<BackupPart[]>(() => initialParts(target))
  const [errors, setErrors] = useState<DraftErrors>({})
  const [busy, setBusy] = useState<'test' | 'save' | null>(null)
  const [result, setResult] = useState<TestResult | null>(null)
  const testStored = useMutation({ mutationFn: testTarget })
  // The settings carry the password or key: not kept once the test is done.
  const testEntered = useMutation({ mutationFn: (settings: TargetSettings) => testSettings(settings), gcTime: 0 })

  const settingsChanged =
    !editing || secretsEntered(draft) || JSON.stringify(settingsFromDraft({ ...draft, name: '' })) !== JSON.stringify(settingsFromDraft({ ...initial, name: '' }))

  function change(patch: Partial<Draft>) {
    setDraft((current) => ({ ...current, ...patch }))
    setResult(null)
    setErrors((current) => {
      const next = { ...current, form: undefined }
      for (const key of Object.keys(patch)) delete next[key as keyof Draft]
      return next
    })
  }

  function chooseProvider(provider: Provider) {
    const next = emptyDraft(provider)
    setDraft({ ...next, name: draft.name })
    setErrors({})
    setResult(null)
  }

  function check(): boolean {
    const found = validateDraft(draft, stored)
    setErrors(found)
    return !hasErrors(found)
  }

  async function test() {
    const found = validateDraft(draft, stored)
    delete found.name
    setErrors(found)
    if (hasErrors(found)) return
    setBusy('test')
    try {
      if (editing && !secretsEntered(draft)) {
        if (settingsChanged) {
          setErrors({ form: 'To test changed settings, enter the password or key again. Saving tests them too.' })
          return
        }
        setResult(await testStored.mutateAsync(target.id))
      } else {
        setResult(await testEntered.mutateAsync(settingsFromDraft(draft)))
      }
    } catch (error) {
      setErrors({ form: errorMessage(error) })
    } finally {
      setBusy(null)
    }
  }

  async function submit(event: FormEvent<HTMLFormElement>) {
    event.preventDefault()
    if (!check()) return
    setBusy('save')
    onSavingChange(true)
    try {
      await onSubmit({ name: draft.name.trim(), settings: settingsFromDraft(draft), settingsChanged, parts })
    } catch (error) {
      setErrors({ form: errorMessage(error) })
      setBusy(null)
    } finally {
      onSavingChange(false)
    }
  }

  const fieldsProps: FieldsProps = { draft, errors, editing, change }
  return (
    <form className="form" onSubmit={submit} noValidate>
      {editing ? null : (
        <RadioGroup aria-label="Where the backups go" value={draft.provider} onValueChange={(value) => value && chooseProvider(value as Provider)}>
          {(Object.keys(PROVIDERS) as Provider[]).map((provider) => (
            <Field key={provider}>
              <Radio value={provider}>
                <RadioIndicator />
              </Radio>
              <div className="choice-text">
                <FieldLabel>{PROVIDERS[provider].label}</FieldLabel>
                <FieldDescription>{PROVIDERS[provider].description}</FieldDescription>
              </div>
            </Field>
          ))}
        </RadioGroup>
      )}
      <TextField
        name="name"
        label="Name"
        value={draft.name}
        error={errors.name}
        placeholder={draft.provider === 's3' ? 'Cloud backups' : 'Storage Box'}
        description="Helps you recognize this place."
        onChange={(name) => change({ name })}
      />
      {draft.provider === 's3' ? <CloudFields {...fieldsProps} /> : <ServerFields {...fieldsProps} />}
      <PartsChoice value={parts} disabled={busy !== null} autoFocus={atParts} onChange={setParts} />
      {result ? <TestOutcome result={result} /> : null}
      {errors.form ? <FormError message={errors.form} /> : null}
      <div className="form-actions">
        <DialogClose disabled={busy !== null}>Cancel</DialogClose>
        <Button disabled={busy !== null} onClick={() => void test()}>
          {busy === 'test' ? 'Testing…' : 'Test connection'}
        </Button>
        <Button type="submit" data-variant="solid" disabled={busy !== null}>
          {busy === 'save' ? (settingsChanged ? 'Connecting…' : 'Saving…') : editing ? 'Save' : 'Set up backups'}
        </Button>
      </div>
    </form>
  )
}

type TargetDialogProps = {
  open: boolean
  target: BackupTarget | null
  atParts?: boolean
  first: boolean
  onOpenChange: (open: boolean) => void
  onSubmit: (request: SaveRequest) => Promise<void>
}

export function TargetDialog({ open, target, atParts = false, first, onOpenChange, onSubmit }: TargetDialogProps) {
  const [saving, setSaving] = useState(false)
  let description = 'Backups are encrypted on this server before they leave it. The storage only ever sees scrambled data.'
  if (target) description = 'Changes are tested before they are saved. They must lead to the same place, with the same backups.'
  else if (first) description += ' After setting it up you get a recovery key: keep it ready to write down.'
  return (
    <FormDialog open={open} onOpenChange={(next, details) => (mayClose(next, saving) ? onOpenChange(next) : details.cancel())}
      title={target ? `Change ${target.name}` : 'Where should backups go?'} description={description}>
      <TargetForm target={target} atParts={atParts} onSubmit={onSubmit} onSavingChange={setSaving} />
    </FormDialog>
  )
}
