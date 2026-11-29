import { Button } from '@ui-sdk/react/button'
import { useEffect, useState, type ReactNode } from 'react'
import { errorMessage } from '../../shared/api/index.ts'
import { usePageTitle } from '../../shared/hooks/index.ts'
import { useMutation } from '../../shared/query/index.ts'
import { hrefFor } from '../../shared/routing/index.ts'
import { useSession } from '../../shared/session/index.ts'
import { LoadingState } from '../../shared/ui/index.ts'
import { consentErrorText, decide, programFacts, readRequest, type AccessRequest, type ConsentParams } from './oauth.ts'
import './oauth.css'

type State =
  | { kind: 'loading' }
  | { kind: 'failed'; message: string }
  | { kind: 'ready'; request: AccessRequest }
  | { kind: 'leaving' }

// A program asks to use the panel on the signed-in person's behalf; the person sees who asks for what.
export function ConsentScreen({ params }: { params: Exclude<ConsentParams, null> }) {
  if ('error' in params) return <ConsentError error={params.error} />
  return <ConsentForm id={params.request} />
}

function ConsentError({ error }: { error: string }) {
  usePageTitle("This program can't connect")
  return (
    <Gate title="This program can't connect">
      <p role="alert">{consentErrorText(error)}</p>
      <p className="muted">Nothing was shared with it. Try connecting again from the program.</p>
      <p className="gate-foot">
        <a href={hrefFor()}>Go to the panel</a>
      </p>
    </Gate>
  )
}

function ConsentForm({ id }: { id: string }) {
  const { user } = useSession()
  const [state, setState] = useState<State>({ kind: 'loading' })
  const [busy, setBusy] = useState<'allow' | 'deny' | null>(null)
  const [error, setError] = useState<string | null>(null)
  // The answer is the way back to the program with its sign-in code: not kept with the mutation.
  const answerRequest = useMutation({ mutationFn: (accept: boolean) => decide(id, accept), gcTime: 0 })
  const name = state.kind === 'ready' ? state.request.client.client_name || 'A program' : ''
  usePageTitle(name ? `Connect ${name}?` : 'Connect a program')

  useEffect(() => {
    let current = true
    readRequest(id).then(
      (request) => current && setState({ kind: 'ready', request }),
      (caught: unknown) => current && setState({ kind: 'failed', message: errorMessage(caught) }),
    )
    return () => {
      current = false
    }
  }, [id])

  async function answer(accept: boolean) {
    setBusy(accept ? 'allow' : 'deny')
    setError(null)
    try {
      const to = await answerRequest.mutateAsync(accept)
      setState({ kind: 'leaving' })
      window.location.assign(to)
    } catch (caught) {
      setError(errorMessage(caught))
      setBusy(null)
    }
  }

  if (state.kind === 'loading' || state.kind === 'leaving') {
    return (
      <div className="gate">
        <LoadingState label={state.kind === 'leaving' ? 'Going back to the program…' : 'Loading…'} />
      </div>
    )
  }
  if (state.kind === 'failed') {
    return (
      <Gate title="This request can't be answered">
        <p role="alert">{state.message}</p>
        <p className="gate-foot">
          <a href={hrefFor()}>Go to the panel</a>
        </p>
      </Gate>
    )
  }

  const { request } = state
  return (
    <Gate title={`Connect ${name}?`}>
      <p>
        <strong>{name}</strong> wants to use ownpanel as <strong>{user.name}</strong>. It can:
      </p>
      <ul className="consent-scopes">
        {request.scopes.map((scope) => (
          <li key={scope.name}>{scope.description || scope.name}</li>
        ))}
      </ul>
      <dl className="consent-facts">
        {programFacts(request.client, request.redirect_uri).map((fact) => (
          <div key={fact.label}>
            <dt>{fact.label}</dt>
            <dd>{fact.value}</dd>
          </div>
        ))}
      </dl>
      <p className="muted">
        The name is what the program calls itself. Allow only programs you set up yourself just now. You can take
        access back any time under Connected programs in your account menu.
      </p>
      {error ? (
        <p className="form-error" role="alert">
          {error}
        </p>
      ) : null}
      <div className="form-actions">
        <Button disabled={busy !== null} onClick={() => void answer(false)}>
          {busy === 'deny' ? 'Denying…' : 'Deny'}
        </Button>
        <Button data-variant="solid" disabled={busy !== null} onClick={() => void answer(true)}>
          {busy === 'allow' ? 'Allowing…' : 'Allow'}
        </Button>
      </div>
    </Gate>
  )
}

function Gate({ title, children }: { title: string; children: ReactNode }) {
  return (
    <div className="gate">
      <div className="gate-card">
        <div className="gate-head">
          <span className="brand">ownpanel</span>
          <h1>{title}</h1>
        </div>
        {children}
      </div>
    </div>
  )
}
