import { Button } from '@ui-sdk/react/button'
import { Field, FieldDescription, FieldError, FieldLabel } from '@ui-sdk/react/field'
import { Input } from '@ui-sdk/react/input'
import { useState, type FormEvent } from 'react'
import { ApiError, errorMessage } from '../shared/api/index.ts'
import { usePageTitle } from '../shared/hooks/index.ts'
import { useMutation } from '../shared/query/index.ts'
import { hrefFor } from '../shared/routing/index.ts'
import {
  codeErrorMessage,
  requestPasswordReset,
  signIn,
  signInErrorMessage,
  validateEmail,
  verifySignIn,
} from '../shared/session/index.ts'
import { PasswordField } from '../shared/ui/index.ts'
import { FORGOT_PATH } from './screen.ts'

type SignInScreenProps = {
  notice: string | null
  passwordReset: boolean
  forgot: boolean
}

export function SignInScreen({ notice, passwordReset, forgot }: SignInScreenProps) {
  return forgot ? <ForgotPasswordForm /> : <SignInForm notice={notice} passwordReset={passwordReset} />
}

function SignInForm({ notice, passwordReset }: { notice: string | null; passwordReset: boolean }) {
  // Set once the password was right and a code is needed next.
  const [codeNeeded, setCodeNeeded] = useState(false)
  const [expired, setExpired] = useState<string | null>(null)
  if (codeNeeded) {
    return (
      <CodeForm
        onExpired={(message) => {
          setExpired(message)
          setCodeNeeded(false)
        }}
        onBack={() => setCodeNeeded(false)}
      />
    )
  }
  return (
    <PasswordForm
      notice={expired ?? notice}
      passwordReset={passwordReset}
      onCodeNeeded={() => {
        setExpired(null)
        setCodeNeeded(true)
      }}
    />
  )
}

type PasswordFormProps = {
  notice: string | null
  passwordReset: boolean
  onCodeNeeded: () => void
}

function PasswordForm({ notice, passwordReset, onCodeNeeded }: PasswordFormProps) {
  const [name, setName] = useState('')
  const [password, setPassword] = useState('')
  const [error, setError] = useState<string | null>(null)
  const [missingName, setMissingName] = useState(false)
  const [busy, setBusy] = useState(false)
  const signInWithPassword = useMutation({
    mutationFn: (input: { name: string; password: string }) => signIn(input.name, input.password),
  })
  usePageTitle('Sign in')

  async function submit(event: FormEvent<HTMLFormElement>) {
    event.preventDefault()
    const trimmed = name.trim()
    if (!trimmed || !password) {
      setMissingName(!trimmed)
      setError(!trimmed ? 'Enter your name or e-mail address.' : 'Enter your password.')
      return
    }
    setBusy(true)
    setError(null)
    try {
      if ((await signInWithPassword.mutateAsync({ name: trimmed, password })) === 'codeNeeded') onCodeNeeded()
    } catch (caught) {
      setError(signInErrorMessage(caught))
      setBusy(false)
    }
  }

  return (
    <div className="gate">
      <form className="gate-card" onSubmit={submit} noValidate>
        <div className="gate-head">
          <span className="brand">ownpanel</span>
          <h1>Sign in</h1>
          {notice ? (
            <p className="notice" role="status">
              {notice}
            </p>
          ) : null}
        </div>
        <Field name="name" invalid={missingName ? true : undefined}>
          <FieldLabel>Name or e-mail address</FieldLabel>
          <Input
            value={name}
            autoComplete="username"
            autoCapitalize="none"
            spellCheck={false}
            autoFocus
            onValueChange={(value) => {
              setName(value)
              setMissingName(false)
              setError(null)
            }}
          />
          {missingName && error ? <FieldError match>{error}</FieldError> : null}
        </Field>
        <PasswordField
          name="password"
          label="Password"
          autoComplete="current-password"
          value={password}
          error={!missingName ? error : null}
          onValueChange={(value) => {
            setPassword(value)
            setError(null)
          }}
        />
        <Button type="submit" data-variant="solid" disabled={busy}>
          {busy ? 'Signing in…' : 'Sign in'}
        </Button>
        {passwordReset ? (
          <p className="gate-foot">
            <a href={hrefFor(FORGOT_PATH)}>Forgot your password?</a>
          </p>
        ) : null}
      </form>
    </div>
  )
}

type CodeFormProps = {
  onExpired: (message: string) => void
  onBack: () => void
}

// The second step: a code from the authenticator app, or one of the backup codes.
function CodeForm({ onExpired, onBack }: CodeFormProps) {
  const [code, setCode] = useState('')
  const [error, setError] = useState<string | null>(null)
  const [busy, setBusy] = useState(false)
  const checkCode = useMutation({ mutationFn: verifySignIn })
  usePageTitle('Enter your code')

  async function submit(event: FormEvent<HTMLFormElement>) {
    event.preventDefault()
    if (!code.trim()) {
      setError('Enter the code from your app or one of your backup codes.')
      return
    }
    setBusy(true)
    setError(null)
    try {
      await checkCode.mutateAsync(code.trim())
    } catch (caught) {
      if (caught instanceof ApiError && caught.code === 'sign_in_expired') {
        onExpired(codeErrorMessage(caught))
        return
      }
      setError(codeErrorMessage(caught))
      setBusy(false)
    }
  }

  return (
    <div className="gate">
      <form className="gate-card" onSubmit={submit} noValidate>
        <div className="gate-head">
          <span className="brand">ownpanel</span>
          <h1>Enter your code</h1>
          <p className="muted">Open your authenticator app and enter the 6-digit code it shows for ownpanel.</p>
        </div>
        <Field name="code" invalid={error ? true : undefined}>
          <FieldLabel>Code</FieldLabel>
          <Input
            value={code}
            autoComplete="one-time-code"
            autoCapitalize="none"
            spellCheck={false}
            autoFocus
            onValueChange={(value) => {
              setCode(value)
              setError(null)
            }}
          />
          <FieldDescription>No phone at hand? Enter one of your backup codes instead.</FieldDescription>
          {error ? <FieldError match>{error}</FieldError> : null}
        </Field>
        <Button type="submit" data-variant="solid" disabled={busy}>
          {busy ? 'Checking…' : 'Sign in'}
        </Button>
        <p className="gate-foot">
          <button type="button" className="link-button" onClick={onBack}>
            Back to sign in
          </button>
        </p>
      </form>
    </div>
  )
}

function ForgotPasswordForm() {
  const [email, setEmail] = useState('')
  const [error, setError] = useState<string | null>(null)
  const sendReset = useMutation({ mutationFn: requestPasswordReset })
  const [sent, setSent] = useState(false)
  usePageTitle('Forgot your password?')

  async function submit(event: FormEvent<HTMLFormElement>) {
    event.preventDefault()
    const invalid = validateEmail(email)
    if (invalid) {
      setError(invalid)
      return
    }
    setError(null)
    try {
      await sendReset.mutateAsync(email.trim())
      setSent(true)
    } catch (caught) {
      setError(errorMessage(caught))
    }
  }

  if (sent) {
    return (
      <div className="gate">
        <div className="gate-card">
          <div className="gate-head">
            <span className="brand">ownpanel</span>
            <h1>Check your e-mail</h1>
            <p role="status">
              If this address belongs to an account, we sent a link to choose a new password. It works for one hour.
            </p>
          </div>
          <p className="gate-foot">
            <a href={hrefFor()}>Back to sign in</a>
          </p>
        </div>
      </div>
    )
  }

  return (
    <div className="gate">
      <form className="gate-card" onSubmit={submit} noValidate>
        <div className="gate-head">
          <span className="brand">ownpanel</span>
          <h1>Forgot your password?</h1>
          <p className="muted">Enter the e-mail address of your account. We'll send you a link to choose a new password.</p>
        </div>
        <Field name="email" invalid={error ? true : undefined}>
          <FieldLabel>E-mail address</FieldLabel>
          <Input
            type="email"
            value={email}
            autoComplete="email"
            autoCapitalize="none"
            spellCheck={false}
            autoFocus
            onValueChange={(value) => {
              setEmail(value)
              setError(null)
            }}
          />
          {error ? <FieldError match>{error}</FieldError> : null}
        </Field>
        <Button type="submit" data-variant="solid" disabled={sendReset.isPending}>
          {sendReset.isPending ? 'Sending…' : 'Send link'}
        </Button>
        <p className="gate-foot">
          <a href={hrefFor()}>Back to sign in</a>
        </p>
      </form>
    </div>
  )
}
