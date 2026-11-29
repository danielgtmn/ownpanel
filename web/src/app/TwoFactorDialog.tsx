import { Button } from '@ui-sdk/react/button'
import { DialogClose } from '@ui-sdk/react/dialog'
import { Field, FieldDescription, FieldError, FieldLabel } from '@ui-sdk/react/field'
import { Input } from '@ui-sdk/react/input'
import { toast } from '@ui-sdk/react/toast'
import { useEffect, useRef, useState, type FormEvent } from 'react'
import { errorMessage, holdReload } from '../shared/api/index.ts'
import { useMutation } from '../shared/query/index.ts'
import {
  codeErrorMessage,
  disableTwoFactor,
  enableTwoFactor,
  newBackupCodes,
  startTwoFactor,
  twoFactorStatus,
  type TwoFactorSetup,
  type TwoFactorStatus,
} from '../shared/session/index.ts'
import { copyText, FormDialog, LoadingState } from '../shared/ui/index.ts'
import { groupSecret, qrPath } from './twoFactor.ts'
import './twoFactor.css'

type Step =
  | { kind: 'loading' }
  | { kind: 'failed'; message: string }
  | { kind: 'status'; status: TwoFactorStatus }
  | { kind: 'setup'; setup: TwoFactorSetup }
  | { kind: 'codes'; codes: string[]; first: boolean }

type TwoFactorDialogProps = {
  open: boolean
  onOpenChange: (open: boolean) => void
}

export function TwoFactorDialog({ open, onOpenChange }: TwoFactorDialogProps) {
  // Backup codes are shown only once: while they are, the dialog closes only through "I've saved them".
  const [showingCodes, setShowingCodes] = useState(false)
  return (
    <FormDialog
      open={open}
      onOpenChange={(next, details) => {
        if (!next && showingCodes) {
          details.cancel()
          return
        }
        onOpenChange(next)
      }}
      title="Two-factor sign-in"
      description="After your password, ownpanel also asks for a code from an app on your phone. Someone who learns your password still can't sign in."
    >
      <TwoFactorSteps
        onShowingCodes={setShowingCodes}
        onDone={() => {
          setShowingCodes(false)
          onOpenChange(false)
        }}
      />
    </FormDialog>
  )
}

function TwoFactorSteps({ onShowingCodes, onDone }: { onShowingCodes: (showing: boolean) => void; onDone: () => void }) {
  const [step, setStep] = useState<Step>({ kind: 'loading' })
  // Ends the hold on reloading for a newer panel version that keeps backup codes on screen.
  const releaseReload = useRef<(() => void) | null>(null)
  // Backup codes are shown once from the step, never kept with the mutations.
  const turnOn = useMutation({ mutationFn: enableTwoFactor, gcTime: 0 })
  const makeNewCodes = useMutation({ mutationFn: newBackupCodes, gcTime: 0 })

  useEffect(() => {
    let current = true
    twoFactorStatus().then(
      (status) => current && setStep({ kind: 'status', status }),
      (error: unknown) => current && setStep({ kind: 'failed', message: errorMessage(error) }),
    )
    return () => {
      current = false
    }
  }, [])

  const showCodes = step.kind === 'codes'
  useEffect(() => {
    onShowingCodes(showCodes)
  }, [showCodes, onShowingCodes])
  useEffect(
    () => () => {
      releaseReload.current?.()
      releaseReload.current = null
    },
    [],
  )

  // Fetches new backup codes and shows them. A newer panel version must not reload the page before they were
  // seen: the hold starts before the request, as the reload is planned as soon as its answer arrives.
  async function showNewCodes(fetchCodes: () => Promise<string[]>, first: boolean) {
    const release = holdReload()
    try {
      const codes = await fetchCodes()
      releaseReload.current?.()
      releaseReload.current = release
      setStep({ kind: 'codes', codes, first })
    } catch (error) {
      release()
      throw error
    }
  }

  function finish() {
    releaseReload.current?.()
    releaseReload.current = null
    onDone()
  }

  switch (step.kind) {
    case 'loading':
      return <LoadingState label="Loading…" />
    case 'failed':
      return (
        <p className="form-error" role="alert">
          {step.message}
        </p>
      )
    case 'status':
      return step.status.enabled ? (
        <EnabledForm status={step.status} onNewCodes={(code) => showNewCodes(() => makeNewCodes.mutateAsync(code), false)} onOff={onDone} />
      ) : (
        <StartForm onStarted={(setup) => setStep({ kind: 'setup', setup })} />
      )
    case 'setup':
      return <ConfirmForm onEnable={(code) => showNewCodes(() => turnOn.mutateAsync(code), true)} setup={step.setup} />
    case 'codes':
      return <BackupCodes codes={step.codes} first={step.first} onDone={finish} />
  }
}

function StartForm({ onStarted }: { onStarted: (setup: TwoFactorSetup) => void }) {
  const [busy, setBusy] = useState(false)
  const [error, setError] = useState<string | null>(null)
  // The new secret is shown from the step, never kept with the mutation.
  const startSetup = useMutation({ mutationFn: startTwoFactor, gcTime: 0 })

  async function start() {
    setBusy(true)
    setError(null)
    try {
      onStarted(await startSetup.mutateAsync())
    } catch (caught) {
      setError(errorMessage(caught))
      setBusy(false)
    }
  }

  return (
    <div className="form">
      <p className="muted">
        Two-factor sign-in is off. You need an authenticator app on your phone, for example Google Authenticator,
        Microsoft Authenticator, Aegis or a password manager that shows sign-in codes.
      </p>
      {error ? (
        <p className="form-error" role="alert">
          {error}
        </p>
      ) : null}
      <div className="form-actions">
        <DialogClose disabled={busy}>Cancel</DialogClose>
        <Button data-variant="solid" disabled={busy} onClick={() => void start()}>
          {busy ? 'Preparing…' : 'Set up'}
        </Button>
      </div>
    </div>
  )
}

function ConfirmForm({ setup, onEnable }: { setup: TwoFactorSetup; onEnable: (code: string) => Promise<void> }) {
  const [code, setCode] = useState('')
  const [error, setError] = useState<string | null>(null)
  const [busy, setBusy] = useState(false)

  async function submit(event: FormEvent<HTMLFormElement>) {
    event.preventDefault()
    if (!code.trim()) {
      setError('Enter the 6-digit code your app shows.')
      return
    }
    setBusy(true)
    setError(null)
    try {
      await onEnable(code.trim())
      toast.success('Two-factor sign-in is on.')
    } catch (caught) {
      setError(codeErrorMessage(caught))
      setBusy(false)
    }
  }

  return (
    <form className="form" onSubmit={submit} noValidate>
      <ol className="twofactor-steps">
        <li>
          <p>Scan this code with your authenticator app.</p>
          <QrCode rows={setup.qr} />
        </li>
        <li>
          <p>Can't scan it? Add an account in the app by hand with this key:</p>
          <p className="twofactor-secret">
            <code>{groupSecret(setup.secret)}</code>
            <Button data-variant="ghost" onClick={() => void copyText(setup.secret)}>
              Copy key
            </Button>
          </p>
        </li>
      </ol>
      <Field name="code" invalid={error ? true : undefined}>
        <FieldLabel>Code from the app</FieldLabel>
        <Input
          value={code}
          inputMode="numeric"
          autoComplete="one-time-code"
          autoFocus
          onValueChange={(value) => {
            setCode(value)
            setError(null)
          }}
        />
        <FieldDescription>Enter the 6-digit code the app shows for ownpanel, to confirm it's set up.</FieldDescription>
        {error ? <FieldError match>{error}</FieldError> : null}
      </Field>
      <div className="form-actions">
        <DialogClose disabled={busy}>Cancel</DialogClose>
        <Button type="submit" data-variant="solid" disabled={busy}>
          {busy ? 'Checking…' : 'Turn on'}
        </Button>
      </div>
    </form>
  )
}

function QrCode({ rows }: { rows: string[] }) {
  const size = rows.length + 8
  return (
    <svg
      className="twofactor-qr"
      viewBox={`-4 -4 ${size} ${size}`}
      role="img"
      aria-label="Code to scan with your authenticator app"
      shapeRendering="crispEdges"
    >
      <rect x={-4} y={-4} width={size} height={size} fill="#fff" />
      <path d={qrPath(rows)} fill="#000" />
    </svg>
  )
}

type EnabledFormProps = {
  status: TwoFactorStatus
  onNewCodes: (code: string) => Promise<void>
  onOff: () => void
}

function EnabledForm({ status, onNewCodes, onOff }: EnabledFormProps) {
  const [code, setCode] = useState('')
  const [error, setError] = useState<string | null>(null)
  const [busy, setBusy] = useState<'codes' | 'off' | null>(null)
  const turnOff = useMutation({ mutationFn: disableTwoFactor })
  const left = status.backup_codes_left

  async function run(action: 'codes' | 'off') {
    if (!code.trim()) {
      setError('Enter a code from your app or one of your backup codes.')
      return
    }
    setBusy(action)
    setError(null)
    try {
      if (action === 'codes') {
        await onNewCodes(code.trim())
      } else {
        await turnOff.mutateAsync(code.trim())
        toast.success('Two-factor sign-in is off. You sign in with your password alone.')
        onOff()
      }
    } catch (caught) {
      setError(codeErrorMessage(caught))
      setBusy(null)
    }
  }

  return (
    // Enter picks neither action: the two do very different things with the same code.
    <form className="form" noValidate onSubmit={(event) => event.preventDefault()}>
      <p>
        Two-factor sign-in is on.{' '}
        {left === 0
          ? 'You have no backup codes left: make new ones, so you can still sign in without your phone.'
          : left === 1
            ? 'You have 1 backup code left.'
            : `You have ${left} backup codes left.`}
      </p>
      <Field name="code" invalid={error ? true : undefined}>
        <FieldLabel>Code from your app or a backup code</FieldLabel>
        <Input
          value={code}
          autoComplete="one-time-code"
          autoCapitalize="none"
          spellCheck={false}
          onValueChange={(value) => {
            setCode(value)
            setError(null)
          }}
        />
        <FieldDescription>Needed for these changes, so nobody else can make them at a computer you left signed in.</FieldDescription>
        {error ? <FieldError match>{error}</FieldError> : null}
      </Field>
      <div className="form-actions">
        <Button data-variant="destructive" disabled={busy !== null} onClick={() => void run('off')}>
          {busy === 'off' ? 'Turning off…' : 'Turn off'}
        </Button>
        <DialogClose disabled={busy !== null}>Close</DialogClose>
        <Button data-variant="solid" disabled={busy !== null} onClick={() => void run('codes')}>
          {busy === 'codes' ? 'Making codes…' : 'New backup codes'}
        </Button>
      </div>
    </form>
  )
}

function BackupCodes({ codes, first, onDone }: { codes: string[]; first: boolean; onDone: () => void }) {
  return (
    <div className="form">
      <p>
        <strong>Save these backup codes now.</strong> They are shown only this once. If you lose your phone, each code
        signs you in one time instead of a code from the app.
        {first ? '' : ' Your old backup codes no longer work.'}
      </p>
      <ul className="twofactor-codes" aria-label="Backup codes">
        {codes.map((code) => (
          <li key={code}>
            <code>{code}</code>
          </li>
        ))}
      </ul>
      <p className="muted">Keep them somewhere safe apart from your phone, for example in a password manager or printed out.</p>
      <div className="form-actions">
        <Button onClick={() => void copyText(codes.join('\n'))}>Copy codes</Button>
        <Button data-variant="solid" onClick={onDone}>
          I've saved them
        </Button>
      </div>
    </div>
  )
}
