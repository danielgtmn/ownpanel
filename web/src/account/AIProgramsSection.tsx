import { confirm } from '@ui-sdk/react/alert-dialog'
import { Button } from '@ui-sdk/react/button'
import { toast } from '@ui-sdk/react/toast'
import { formatDateTime } from '../shared/format/index.ts'
import { useMutation, useQuery, wentThrough } from '../shared/query/index.ts'
import { copyText, Section } from '../shared/ui/index.ts'
import { APP_PASSWORD_PLACEHOLDER, claudeCommand, programName, programSettings, rightsText } from './aiPrograms.ts'
import {
  accountErrorMessage,
  isSessionEnded,
  loadConnectedPrograms,
  removeConnectedProgram,
  type AIPrograms,
  type ConnectedProgram,
} from './api.ts'
import { connectedProgramsKey } from './queries.ts'

// AI programs: those connected to the mailbox (with what they may do), and the address and example settings
// for programs set up by hand with an app password.
export function AIProgramsSection({
  ai,
  onCreateAppPassword,
}: {
  ai: AIPrograms
  // Opens the dialog that creates an app password; absent when the server can't create them.
  onCreateAppPassword?: () => void
}) {
  const programs = useQuery({ queryKey: connectedProgramsKey, queryFn: loadConnectedPrograms, enabled: ai.allowed })
  const remove = useMutation({
    mutationFn: (program: ConnectedProgram) => removeConnectedProgram(program.id),
    // A session that ended leads back to signing in; nothing to say then.
    meta: { errorToast: (err) => (isSessionEnded(err) ? null : accountErrorMessage(err)) },
  })

  if (!ai.allowed) {
    return (
      <Section title="Connected programs" description="Programs such as AI assistants that read and organise your mail.">
        <p className="muted account-empty">
          The people who manage your mail turned this off for your mailbox. Ask them if you need it.
        </p>
      </Section>
    )
  }

  async function disconnect(program: ConnectedProgram) {
    const yes = await confirm({
      title: `Remove ${program.name}?`,
      description: "It can't use your mailbox any more, at once. To use it again, connect it again from the program.",
      confirmLabel: 'Remove program',
      cancelLabel: 'Keep it',
    })
    if (!yes) return
    if (await wentThrough(remove.mutateAsync(program))) toast.success(`${program.name} was removed.`)
  }

  const listError = programs.isError && !isSessionEnded(programs.error) ? accountErrorMessage(programs.error) : ''
  const examples = [
    { label: 'Claude Code', value: claudeCommand(ai.url) },
    { label: 'Other programs', value: programSettings(ai.url) },
  ]
  return (
    <Section
      title="Connected programs"
      description="An AI assistant can search and read your mail, and that of mailboxes you have access to. What else it may do, you decide when you connect it."
    >
      <div className="account-apps">
        <h4 className="account-collection-title">Connected now</h4>
        {listError ? (
          <p className="form-error" role="alert">
            {listError}
          </p>
        ) : programs.data ? (
          <ConnectedProgramsList programs={programs.data} onRemove={(program) => void disconnect(program)} />
        ) : (
          <p className="muted account-empty">Loading…</p>
        )}
      </div>
      <p className="muted">
        To connect a program such as Claude or ChatGPT, give it the address below. It sends you here to sign in and
        choose what it may do.
      </p>
      <dl className="account-client">
        <div>
          <dt>Address</dt>
          <dd>
            <code>{ai.url}</code>
            <Button className="copy-button" onClick={() => copyText(ai.url)}>
              Copy<span className="visually-hidden"> address for programs</span>
            </Button>
          </dd>
        </div>
        <div>
          <dt>Set up by hand</dt>
          <dd className="account-by-hand">
            <span>
              Programs you set up yourself use an app password of their own; delete it to cut the program off. They may
              do everything, including sending mail.
            </span>
            {onCreateAppPassword ? (
              <Button onClick={onCreateAppPassword}>
                Add app password<span className="visually-hidden"> for a program</span>
              </Button>
            ) : null}
          </dd>
        </div>
      </dl>
      {examples.map((example) => (
        <div className="account-example" key={example.label}>
          <div className="account-example-head">
            <strong>{example.label}</strong>
            <Button className="copy-button" onClick={() => copyText(example.value)}>
              Copy<span className="visually-hidden"> setting for {example.label}</span>
            </Button>
          </div>
          <pre>
            <code>{example.value}</code>
          </pre>
        </div>
      ))}
      <p className="muted">
        Replace {APP_PASSWORD_PLACEHOLDER} with the app password. Mail can contain text written to mislead an assistant:
        check what it suggests before you let it move, delete or send mail.
      </p>
    </Section>
  )
}

export function ConnectedProgramsList({
  programs,
  onRemove,
}: {
  programs: ConnectedProgram[]
  onRemove: (program: ConnectedProgram) => void
}) {
  if (programs.length === 0) {
    return (
      <p className="muted account-empty">
        No programs connected yet. When you connect one, it shows up here and you can remove it again.
      </p>
    )
  }
  return (
    <ul aria-label="Connected programs">
      {programs.map((program) => (
        <li className="account-app" key={program.id}>
          <div className="account-app-main">
            <strong>{programName(program)}</strong>
            <ul className="record-facts">
              <li>{program.host}</li>
              <li>{rightsText(program.rights)}</li>
              <li>Connected {formatDateTime(program.created_at)}</li>
              <li>{program.last_used_at ? `Last used ${formatDateTime(program.last_used_at)}` : 'Not used yet'}</li>
            </ul>
          </div>
          <Button data-variant="destructive" pendingAnnouncement="Removing" onClick={() => onRemove(program)}>
            Remove<span className="visually-hidden"> {program.name}</span>
          </Button>
        </li>
      ))}
    </ul>
  )
}
