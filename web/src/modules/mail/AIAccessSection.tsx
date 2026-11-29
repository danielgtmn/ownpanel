import { Field, FieldDescription, FieldLabel } from '@ui-sdk/react/field'
import { Switch, SwitchThumb } from '@ui-sdk/react/switch'
import { useState } from 'react'
import { useMutation } from '../../shared/query/index.ts'
import { Section } from '../../shared/ui/index.ts'
import { changeAIAccess, mayUseAI } from './aiAccess.ts'
import { setMailDomainMayUseAI } from './api.ts'
import type { MailDomain } from './types.ts'

// AIAccessSection lets the domain owner keep every mailbox of the domain from AI programs at once.
// Single mailboxes have their own switch in their row.
export function AIAccessSection({ mail, onChange }: { mail: MailDomain; onChange: () => Promise<void> | void }) {
  const [busy, setBusy] = useState(false)
  const allowAI = useMutation({
    mutationFn: ({ domain, allowed }: { domain: string; allowed: boolean }) => setMailDomainMayUseAI(domain, allowed),
  })
  const allowed = mayUseAI(mail)

  async function change(next: boolean) {
    setBusy(true)
    try {
      await changeAIAccess(
        `the mailboxes of ${mail.domain}`,
        next,
        (value) => allowAI.mutateAsync({ domain: mail.domain, allowed: value }),
        onChange,
      )
    } finally {
      setBusy(false)
    }
  }

  return (
    <Section title="AI programs">
      <Field className="mail-apps-switch mail-ai-switch">
        <Switch checked={allowed} disabled={busy} onCheckedChange={(next) => void change(next === true)}>
          <SwitchThumb />
        </Switch>
        <div className="choice-text">
          <FieldLabel>Mailboxes of this domain may be used from AI programs</FieldLabel>
          <FieldDescription>
            Programs such as AI assistants can read and organise the mail of these mailboxes with an app password.
            When off, no mailbox of this domain can be used that way; when on, each mailbox can still be turned off
            on its own.
          </FieldDescription>
        </div>
      </Field>
    </Section>
  )
}
