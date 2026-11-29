import { Button } from '@ui-sdk/react/button'
import { copyText, Section } from '../shared/ui/index.ts'
import { APP_PASSWORD_PLACEHOLDER, claudeCommand, programSettings } from './aiPrograms.ts'
import type { AIPrograms } from './api.ts'

// AI programs: the address and example settings for programs set up by hand, with an app password.
export function AIProgramsSection({ ai }: { ai: AIPrograms }) {
  if (!ai.allowed) {
    return (
      <Section title="AI programs" description="Programs such as AI assistants that read and organise your mail.">
        <p className="muted account-empty">
          The people who manage your mail turned this off for your mailbox. Ask them if you need it.
        </p>
      </Section>
    )
  }
  const examples = [
    { label: 'Claude Code', value: claudeCommand(ai.url) },
    { label: 'Other programs', value: programSettings(ai.url) },
  ]
  return (
    <Section
      title="AI programs"
      description="An AI assistant can search, read and organise your mail, and that of mailboxes you have access to. It can't send mail."
    >
      <dl className="account-client">
        <div>
          <dt>Address</dt>
          <dd>
            <code>{ai.url}</code>
            <Button className="copy-button" onClick={() => copyText(ai.url)}>
              Copy<span className="visually-hidden"> address for AI programs</span>
            </Button>
          </dd>
        </div>
        <div>
          <dt>Password</dt>
          <dd>
            <span>An app password of its own: create one above for each program, and revoke it to cut the program off.</span>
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
        check what it suggests before you let it move or delete mail.
      </p>
    </Section>
  )
}
