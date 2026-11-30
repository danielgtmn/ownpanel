import { confirm } from '@ui-sdk/react/alert-dialog'
import { Button } from '@ui-sdk/react/button'
import { Field, FieldDescription, FieldLabel } from '@ui-sdk/react/field'
import { Switch, SwitchThumb } from '@ui-sdk/react/switch'
import { Textarea } from '@ui-sdk/react/textarea'
import { toast } from '@ui-sdk/react/toast'
import { useState, type FormEvent, type ReactNode } from 'react'
import { errorMessage } from '../../shared/api/index.ts'
import { useMutation } from '../../shared/query/index.ts'
import { copyText, Section } from '../../shared/ui/index.ts'
import { databaseCAHref, exposeDatabase } from './api.ts'
import { MAX_ALLOWED_NETWORKS, opensToEveryone, parseNetworks } from './rules.ts'
import type { Database } from './types.ts'

function Fact({ label, children }: { label: string; children: ReactNode }) {
  return (
    <div className="database-fact">
      <dt>{label}</dt>
      <dd>{children}</dd>
    </div>
  )
}

function CopyValue({ label, value }: { label: string; value: string }) {
  return (
    <Fact label={label}>
      <code className="database-value">{value}</code>
      <Button onClick={() => copyText(value)}>
        Copy<span className="visually-hidden"> {label.toLowerCase()}</span>
      </Button>
    </Fact>
  )
}

/** Reaching a database from outside the server: off by default, with the networks that may connect. */
export function OutsideSection({ db }: { db: Database }) {
  const outside = db.connection.outside
  const canChange = db.can_change && db.state === 'ready'
  const [enabled, setEnabled] = useState(Boolean(outside))
  const [networks, setNetworks] = useState((outside?.allow ?? []).join('\n'))
  const [error, setError] = useState<string | null>(null)
  const save = useMutation({ mutationFn: (v: { enabled: boolean; allow: string[] }) => exposeDatabase(db.name, v.enabled, v.allow) })

  if (!outside && !(canChange && db.public_offered)) {
    if (!canChange) return null
    return (
      <Section title="Reachable from outside">
        <p className="muted">
          {db.public_unknown
            ? "Can't tell right now whether this server lets programs elsewhere reach its databases. Try again in a moment."
            : 'This server keeps databases to itself: only its own apps reach them. Its administrator can allow reaching databases from elsewhere when setting up the server.'}
        </p>
      </Section>
    )
  }

  const list = parseNetworks(networks)
  const everyone = enabled && opensToEveryone(list)
  const wasEveryone = Boolean(outside) && opensToEveryone(outside?.allow ?? [])
  const changed = enabled !== Boolean(outside) || (enabled && list.join(',') !== (outside?.allow ?? []).join(','))

  async function submit(event: FormEvent<HTMLFormElement>) {
    event.preventDefault()
    if (enabled && list.length > MAX_ALLOWED_NETWORKS) return setError(`Enter at most ${MAX_ALLOWED_NETWORKS} networks.`)
    if (!changed) return setError('Nothing was changed.')
    const turning = Boolean(outside) !== enabled
    if (!turning && enabled && everyone && !wasEveryone) {
      const yes = await confirm({
        title: `Let everyone try to connect to ${db.name}?`,
        description:
          'Everyone on the internet can then try to connect, not only the networks named so far; only the password keeps them out.',
        confirmLabel: 'Let everyone try',
        cancelLabel: 'Cancel',
      })
      if (!yes) return
    }
    if (turning) {
      const yes = await confirm({
        title: enabled ? `Make ${db.name} reachable from outside?` : `Close ${db.name} to the outside?`,
        description: enabled
          ? everyone
            ? 'Everyone on the internet can try to connect; only the password keeps them out. The database restarts for a few seconds.'
            : 'Only the networks you named can connect. The database restarts for a few seconds.'
          : 'Programs elsewhere can no longer connect. Apps on this server keep their connection. The database restarts for a few seconds.',
        confirmLabel: enabled ? 'Make reachable' : 'Close to the outside',
        cancelLabel: 'Cancel',
      })
      if (!yes) return
    }
    setError(null)
    try {
      const got = await save.mutateAsync({ enabled, allow: enabled ? list : [] })
      for (const p of got.problems ?? []) toast.warning(p)
      toast.success(
        !enabled
          ? `${db.name} can no longer be reached from outside.`
          : turning
            ? `${db.name} can be reached from outside on port ${got.connection.outside?.port}.`
            : 'The allowed networks were saved.',
      )
    } catch (err) {
      setError(errorMessage(err))
    }
  }

  return (
    <Section
      title="Reachable from outside"
      description="Programs elsewhere, like a database tool on your computer, can connect to the database. Every connection is encrypted and needs the password."
    >
      {outside ? (
        <>
          {outside.problem ? (
            <p className="database-warning" role="status">
              {outside.problem}
            </p>
          ) : null}
          {outside.ca_notice ? (
            <p className="database-warning" role="status">
              {outside.ca_notice}
            </p>
          ) : null}
          <dl className="database-facts">
            {outside.host ? (
              <CopyValue label="Server" value={outside.host} />
            ) : (
              <Fact label="Server">
                <span>Not known: give the panel a domain in the settings, or use your server&apos;s address.</span>
              </Fact>
            )}
            <Fact label="Port">{outside.port}</Fact>
            <CopyValue label="Connection address" value={outside.url} />
            <Fact label="Allowed networks">
              {outside.allow.length === 0 ? <span>Everyone</span> : <span className="database-value">{outside.allow.join(', ')}</span>}
            </Fact>
          </dl>
          {outside.host ? null : <p className="muted">In the connection address, put your server&apos;s address in place of SERVER.</p>}
          <div className="database-row">
            <p className="muted">
              The connection address checks that it really reaches this server. Save the certificate authority as
              ownpanel-ca.pem where you connect from.
            </p>
            <Button render={<a href={databaseCAHref(db.name)} download="ownpanel-ca.pem" />}>Download certificate authority</Button>
          </div>
          <p className="muted">
            If a firewall stands in front of the server, for example at your hosting provider, open port {outside.port} there.
          </p>
        </>
      ) : null}
      {canChange && (db.public_offered || outside) ? (
        <form className="form database-outside" onSubmit={submit} noValidate>
          <Field className="database-switch">
            <Switch
              checked={enabled}
              onCheckedChange={(next) => {
                setEnabled(next === true)
                setError(null)
              }}
            >
              <SwitchThumb />
            </Switch>
            <div className="choice-text">
              <FieldLabel>Reachable from outside</FieldLabel>
              <FieldDescription>
                {enabled ? 'Programs elsewhere can connect from the networks below.' : 'Off: only apps on this server reach the database.'}
              </FieldDescription>
            </div>
          </Field>
          {enabled ? (
            <Field name="networks">
              <FieldLabel>Allowed networks</FieldLabel>
              <Textarea
                value={networks}
                rows={3}
                autoComplete="off"
                autoCapitalize="none"
                spellCheck={false}
                placeholder="For example 203.0.113.0/24"
                onValueChange={(value) => {
                  setNetworks(value)
                  setError(null)
                }}
              />
              <FieldDescription>One address or network per line, like 203.0.113.0/24. Only they can connect.</FieldDescription>
            </Field>
          ) : null}
          {everyone ? (
            <p className="database-warning" role="status">
              {list.length === 0
                ? 'With no networks named, everyone on the internet can try to connect, and only the password keeps them out.'
                : '0.0.0.0/0 and ::/0 stand for every address: everyone on the internet can try to connect, and only the password keeps them out.'}{' '}
              Name the networks you connect from if you can.
            </p>
          ) : null}
          {error ? (
            <p className="form-error" role="alert">
              {error}
            </p>
          ) : null}
          <div className="form-actions">
            <Button type="submit" disabled={save.isPending || !changed}>
              {save.isPending ? 'Saving…' : 'Save'}
            </Button>
          </div>
        </form>
      ) : null}
    </Section>
  )
}
