import { Button } from '@ui-sdk/react/button'
import { Field, FieldDescription, FieldError, FieldLabel } from '@ui-sdk/react/field'
import { Input } from '@ui-sdk/react/input'
import { errorMessage } from '../../shared/api/index.ts'
import { useQuery } from '../../shared/query/index.ts'
import {
  appAvailabilityQuery,
  AppsStatus,
  buildAvailabilityQuery,
  BuildsStatus,
  getMailReadiness,
  healthLine,
  installCommand,
  INSTALLER_URL,
  LockedField,
  mailReadinessKey,
  ServerCommand,
  type PanelSettings,
} from '../../shared/settings/index.ts'
import { LoadingState, StatusBadge } from '../../shared/ui/index.ts'
import type { MailDraft } from './wizard.ts'

export type MailErrors = { host?: string; postmaster?: string; form?: string }

// The two checks only the hosting provider can fix; they never stop the setup.
function MailReadiness({ host }: { host: string }) {
  const readiness = useQuery({
    queryKey: mailReadinessKey(host),
    queryFn: ({ signal }) => getMailReadiness(host, signal),
    enabled: host !== '',
    meta: { slow: true },
  })
  if (!host) return null
  return (
    <div className="mail-health">
      <div className="mail-health-head">
        <h3>What your hosting provider may need to do</h3>
        {readiness.status === 'success' ? (
          <Button pendingAnnouncement="Checking" onClick={() => readiness.refetch()}>
            Check again
          </Button>
        ) : null}
      </div>
      {readiness.status === 'pending' ? <p className="muted">Checking…</p> : null}
      {readiness.status === 'error' ? (
        <p className="muted">Couldn't check this. {errorMessage(readiness.error)}</p>
      ) : null}
      {readiness.status === 'success' ? (
        <ul className="mail-health-list" aria-label="What your hosting provider may need to do">
          {readiness.data.checks.map((check) => {
            const line = healthLine(check, readiness.data.mail_host)
            return (
              <li key={check.id} className="mail-health-item">
                <div className="mail-health-row">
                  <span className="mail-health-title">{line.title}</span>
                  <StatusBadge tone={line.tone}>{line.badge}</StatusBadge>
                </div>
                {line.hint && check.state !== 'ok' ? <p className="muted">{line.hint}</p> : null}
              </li>
            )
          })}
        </ul>
      ) : null}
      <p className="muted">You can finish without these. Until they are fine, other servers may turn mail from here away.</p>
    </div>
  )
}

export function MailStep({
  settings,
  installed,
  draft,
  onDraftChange,
  onHostBlur,
  checkedHost,
  errors,
}: {
  settings: PanelSettings
  installed: boolean | null
  draft: MailDraft
  onDraftChange: (draft: MailDraft, field: 'host' | 'postmaster') => void
  onHostBlur: () => void
  checkedHost: string
  errors: MailErrors
}) {
  if (installed === null) return <LoadingState label="Looking for the mail service…" />
  if (!installed) {
    return (
      <div className="wizard-fields wizard-wide">
        <p className="notice">This server has no mail service yet, so it can't send or receive e-mail.</p>
        <p>To add it, run the installer again on the server. Your sites and settings stay as they are.</p>
        <ServerCommand command={`curl -fsSL ${INSTALLER_URL} | sudo bash`} label="Command that adds the mail service" />
      </div>
    )
  }
  return (
    <>
      <div className="wizard-fields">
        {settings.mail_host_locked ? (
          <LockedField label="Name of the mail server" value={settings.mail_host} />
        ) : (
          <Field name="mail-host" invalid={errors.host ? true : undefined}>
            <FieldLabel>Name of the mail server</FieldLabel>
            <Input
              value={draft.host}
              placeholder="mail.example.com"
              autoComplete="off"
              autoCapitalize="none"
              spellCheck={false}
              onValueChange={(host) => onDraftChange({ ...draft, host }, 'host')}
              onBlur={onHostBlur}
            />
            <FieldDescription>Mail programs connect to this name. It has to point to this server.</FieldDescription>
            {errors.host ? <FieldError match>{errors.host}</FieldError> : null}
          </Field>
        )}
        <Field name="postmaster" invalid={errors.postmaster ? true : undefined}>
          <FieldLabel>Postmaster address</FieldLabel>
          <Input
            type="email"
            value={draft.postmaster}
            placeholder="you@example.com"
            autoComplete="email"
            onValueChange={(postmaster) => onDraftChange({ ...draft, postmaster }, 'postmaster')}
          />
          <FieldDescription>Optional. Other mail servers report problems to postmaster@; those reports go on here.</FieldDescription>
          {errors.postmaster ? <FieldError match>{errors.postmaster}</FieldError> : null}
        </Field>
        {errors.form ? (
          <p className="form-error" role="alert">
            {errors.form}
          </p>
        ) : null}
      </div>
      <MailReadiness host={checkedHost} />
    </>
  )
}

export function ServerStep() {
  const builds = useQuery(buildAvailabilityQuery)
  const apps = useQuery(appAvailabilityQuery)
  const command = installCommand(builds.data, apps.data)
  return (
    <>
      <ul className="capability-list" aria-label="What this server can do">
        {[
          { key: 'builds', query: builds, render: () => (builds.data ? <BuildsStatus info={builds.data} /> : null) },
          { key: 'apps', query: apps, render: () => (apps.data ? <AppsStatus info={apps.data} /> : null) },
        ].map(({ key, query, render }) => (
          <li key={key} className="capability">
            {query.status === 'pending' ? <LoadingState label="Checking…" /> : null}
            {query.status === 'error' ? (
              <div className="notice capability-failed">
                <span>{errorMessage(query.error)}</span>
                <Button pendingAnnouncement="Loading" onClick={() => query.refetch()}>
                  Try again
                </Button>
              </div>
            ) : null}
            {query.status === 'success' ? render() : null}
          </li>
        ))}
      </ul>
      {command ? (
        <div className="wizard-fields wizard-wide">
          <p>The panel can't set this up itself. Run this on the server; your sites and settings stay as they are:</p>
          <ServerCommand command={command} label="Command that sets up what is missing" />
        </div>
      ) : null}
    </>
  )
}
