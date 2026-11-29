import { Button } from '@ui-sdk/react/button'
import { Field, FieldDescription, FieldLabel } from '@ui-sdk/react/field'
import { Input } from '@ui-sdk/react/input'
import { Select, SelectContent, SelectItem, SelectTrigger, SelectValue } from '@ui-sdk/react/select'
import { toast } from '@ui-sdk/react/toast'
import { useState, type FormEvent } from 'react'
import { errorMessage } from '../../shared/api/index.ts'
import { Section } from '../../shared/ui/index.ts'
import { saveAppSettings } from './api.ts'
import { appPresets, DEFAULT_APP_SETTINGS, validateAppSettings } from './releases.ts'
import type { Site } from './types.ts'

type Props = {
  site: Site
  onChanged: () => Promise<void>
}

/** How an app site is checked when a version goes live, and how it is built. */
export function AppSettingsSection({ site, onChanged }: Props) {
  const current = site.app ?? DEFAULT_APP_SETTINGS
  const [path, setPath] = useState(current.health_path)
  const [seconds, setSeconds] = useState(String(current.health_timeout_seconds))
  const [preset, setPreset] = useState(current.preset)
  const [error, setError] = useState<string | null>(null)
  const [busy, setBusy] = useState(false)
  const changed =
    path !== current.health_path || seconds !== String(current.health_timeout_seconds) || preset !== current.preset

  async function save(event: FormEvent<HTMLFormElement>) {
    event.preventDefault()
    const wait = Number(seconds)
    const problem = validateAppSettings(path, wait)
    if (problem) {
      setError(problem)
      return
    }
    setError(null)
    setBusy(true)
    try {
      await saveAppSettings(site.name, { health_path: path, health_timeout_seconds: wait, preset })
      toast.success('App settings saved.')
      await onChanged()
    } catch (err) {
      setError(errorMessage(err))
    } finally {
      setBusy(false)
    }
  }

  return (
    <Section
      title="Starting new versions"
      description="A new version starts next to the live one. Visitors are moved to it only once it answers; if it doesn't, the live version stays."
    >
      <form className="form" onSubmit={save} noValidate>
        <Field name="health_path" invalid={error ? true : undefined}>
          <FieldLabel>Address to check</FieldLabel>
          <Input
            value={path}
            autoComplete="off"
            autoCapitalize="none"
            spellCheck={false}
            placeholder="/"
            onValueChange={(value) => {
              setPath(value)
              setError(null)
            }}
          />
          <FieldDescription>The page that must answer before the version goes live, like / or /health.</FieldDescription>
        </Field>
        <Field name="health_timeout_seconds">
          <FieldLabel>Seconds to wait</FieldLabel>
          <Input
            value={seconds}
            inputMode="numeric"
            autoComplete="off"
            onValueChange={(value) => {
              setSeconds(value)
              setError(null)
            }}
          />
          <FieldDescription>How long a new version may take to answer, from 5 to 600 seconds.</FieldDescription>
        </Field>
        <Field name="preset">
          <FieldLabel>Kind of app</FieldLabel>
          <Select value={preset} onValueChange={(value) => setPreset(value ?? '')}>
            <SelectTrigger>
              <SelectValue>{appPresets.find((p) => p.value === preset)?.label ?? preset}</SelectValue>
            </SelectTrigger>
            <SelectContent>
              {appPresets.map((p) => (
                <SelectItem key={p.value || 'auto'} value={p.value}>
                  {p.label}
                </SelectItem>
              ))}
            </SelectContent>
          </Select>
          <FieldDescription>Used when your source doesn't bring its own build recipe.</FieldDescription>
        </Field>
        {error ? (
          <p className="form-error" role="alert">
            {error}
          </p>
        ) : null}
        <div className="form-actions">
          <Button type="submit" data-variant="solid" disabled={busy || !changed}>
            {busy ? 'Saving…' : 'Save'}
          </Button>
        </div>
      </form>
    </Section>
  )
}
