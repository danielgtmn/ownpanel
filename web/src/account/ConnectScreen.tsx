import { Button } from '@ui-sdk/react/button'
import { Checkbox, CheckboxIndicator } from '@ui-sdk/react/checkbox'
import { Field, FieldDescription, FieldLabel } from '@ui-sdk/react/field'
import { useState } from 'react'
import { useMutation, useQuery } from '../shared/query/index.ts'
import { LoadingState } from '../shared/ui/index.ts'
import {
  DEFAULT_RIGHTS,
  PROGRAM_RIGHTS,
  answerAndReturn,
  programName,
  rightLocked,
  toggleRight,
} from './aiPrograms.ts'
import {
  accountErrorMessage,
  answerConnectRequest,
  loadConnectRequest,
  signOut,
  type Me,
  type ProgramInfo,
  type ProgramRight,
} from './api.ts'
import { connectRequestKey } from './queries.ts'
import { SignInForm } from './SignInForm.tsx'

// The page a program sends the person to when it asks to be connected to their mailbox
// (wiki/Groupware-Architecture.md, G7b): who is asking, signing in with the mailbox password, and what the
// program may do. Both answers lead back to the program.
export function ConnectScreen({
  host,
  requestId,
  me,
  notice,
  onSignedIn,
  onSignedOut,
  onLeave,
}: {
  host: string
  requestId: string
  // null: nobody is signed in on this page.
  me: Me | null
  notice: string | null
  onSignedIn: (me: Me) => void
  onSignedOut: () => void
  // Leaves the request for the mailbox's own page.
  onLeave: () => void
}) {
  const request = useQuery({
    queryKey: connectRequestKey(requestId),
    queryFn: () => loadConnectRequest(requestId),
    // Answering ends the request; loading it again then would show it as expired while the browser leaves.
    meta: { refreshAfterChanges: false },
  })

  if (request.isPending) {
    return (
      <div className="gate">
        <LoadingState label="Loading…" />
      </div>
    )
  }
  if (request.isError) {
    return <ConnectGone host={host} message={accountErrorMessage(request.error)} onLeave={onLeave} />
  }
  const program = request.data.program
  if (!me) {
    return (
      <SignInForm
        host={host}
        notice={notice}
        onSignedIn={onSignedIn}
        title={`Connect ${program.name}`}
        lead={<ProgramFacts program={program} />}
      />
    )
  }
  return <ConsentCard host={host} requestId={requestId} program={program} me={me} onSignedOut={onSignedOut} />
}

// Who is asking: the name (marked when the program gave it itself), where it comes from and where the
// answer goes.
export function ProgramFacts({ program }: { program: ProgramInfo }) {
  return (
    <div className="connect-program">
      <p>
        <strong>{programName(program)}</strong> wants to use your mailbox.
      </p>
      <ul className="record-facts">
        <li>From {program.host}</li>
        <li>Returns to {program.redirect_host}</li>
      </ul>
      {program.self_reported ? (
        <p className="muted">
          Only connect it if you started this yourself, in a program you trust: anyone can give a program this name.
        </p>
      ) : null}
    </div>
  )
}

function ConnectGone({ host, message, onLeave }: { host: string; message: string; onLeave: () => void }) {
  return (
    <div className="gate">
      <div className="gate-card">
        <div className="gate-head">
          <span className="brand">{host}</span>
          <h1>Can't connect the program</h1>
          <p className="muted" role="alert">
            {message}
          </p>
        </div>
        <Button onClick={onLeave}>Go to your mailbox's page</Button>
      </div>
    </div>
  )
}

export function ConsentCard({
  host,
  requestId,
  program,
  me,
  onSignedOut,
  initialRights = DEFAULT_RIGHTS,
}: {
  host: string
  requestId: string
  program: ProgramInfo
  me: Me
  onSignedOut: () => void
  initialRights?: ProgramRight[]
}) {
  const [rights, setRights] = useState<ProgramRight[]>(initialRights)
  const [error, setError] = useState('')
  const [leaving, setLeaving] = useState(false)
  // Failures show next to the buttons.
  const answer = useMutation({
    mutationFn: ({ accept, rights }: { accept: boolean; rights: ProgramRight[] }) =>
      answerConnectRequest(requestId, accept, rights),
  })
  const endSession = useMutation({ mutationFn: signOut, meta: { changesNoData: true } })
  const busy = answer.isPending || leaving

  async function decide(accept: boolean) {
    setError('')
    try {
      await answerAndReturn(
        () => answer.mutateAsync({ accept, rights }),
        (url) => {
          setLeaving(true)
          window.location.assign(url)
        },
      )
    } catch (err) {
      setError(accountErrorMessage(err))
    }
  }

  async function switchMailbox() {
    try {
      await endSession.mutateAsync()
    } catch {
      // Signed out here either way.
    }
    onSignedOut()
  }

  return (
    <div className="gate">
      <div className="gate-card connect-card">
        <div className="gate-head">
          <span className="brand">{host}</span>
          <h1>Connect {program.name}</h1>
          <ProgramFacts program={program} />
        </div>
        <p className="connect-mailbox">
          Mailbox <strong>{me.address}</strong>{' '}
          <button type="button" className="link-button" disabled={busy} onClick={() => void switchMailbox()}>
            Use another mailbox
          </button>
        </p>
        <fieldset className="connect-rights" disabled={busy}>
          <legend>What it may do</legend>
          {PROGRAM_RIGHTS.map((choice) => {
            const locked = rightLocked(rights, choice.right)
            return (
              <Field className="account-choice" key={choice.right}>
                <Checkbox
                  checked={rights.includes(choice.right)}
                  disabled={locked || busy}
                  onCheckedChange={(next) => setRights((current) => toggleRight(current, choice.right, next === true))}
                >
                  <CheckboxIndicator />
                </Checkbox>
                <div className="choice-text">
                  <FieldLabel>{choice.label}</FieldLabel>
                  <FieldDescription>{choice.description}</FieldDescription>
                </div>
              </Field>
            )
          })}
        </fieldset>
        <p className="muted connect-note">
          Mail can contain text written to mislead an AI program. You can remove the program at any time on your
          mailbox's page; changing your password removes every connected program.
        </p>
        {error ? (
          <p className="form-error" role="alert">
            {error}
          </p>
        ) : null}
        {leaving ? (
          <p className="muted" role="status">
            Returning to {program.redirect_host}…
          </p>
        ) : null}
        <div className="connect-actions">
          <Button data-variant="solid" disabled={busy} onClick={() => void decide(true)}>
            Allow
          </Button>
          <Button disabled={busy} onClick={() => void decide(false)}>
            Deny
          </Button>
        </div>
      </div>
    </div>
  )
}
