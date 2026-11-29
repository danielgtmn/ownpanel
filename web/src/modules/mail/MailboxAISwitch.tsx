import { Field, FieldDescription, FieldLabel } from '@ui-sdk/react/field'
import { Switch, SwitchThumb } from '@ui-sdk/react/switch'
import { useState } from 'react'
import { useMutation } from '../../shared/query/index.ts'
import { changeAIAccess, mailboxAIText, mayUseAI } from './aiAccess.ts'
import { setMailboxMayUseAI } from './api.ts'
import type { Mailbox } from './types.ts'

// MailboxAISwitch lets the domain owner keep one mailbox from AI programs. While the whole domain is
// kept from them (domainAllowed false), the switch shows that and can't be changed here.
export function MailboxAISwitch({
  mailbox,
  domainAllowed,
  onChanged,
}: {
  mailbox: Mailbox
  domainAllowed: boolean
  onChanged: () => Promise<void>
}) {
  const [busy, setBusy] = useState(false)
  const allowAI = useMutation({
    mutationFn: ({ id, allowed }: { id: string; allowed: boolean }) => setMailboxMayUseAI(id, allowed),
  })
  const allowed = mayUseAI(mailbox)

  async function change(next: boolean) {
    setBusy(true)
    try {
      await changeAIAccess(mailbox.address, next, (value) => allowAI.mutateAsync({ id: mailbox.id, allowed: value }), onChanged)
    } finally {
      setBusy(false)
    }
  }

  return (
    <Field className="mail-apps-switch mail-ai-switch" disabled={!domainAllowed}>
      <Switch
        checked={allowed && domainAllowed}
        disabled={busy || !domainAllowed}
        onCheckedChange={(next) => void change(next === true)}
      >
        <SwitchThumb />
      </Switch>
      <div className="choice-text">
        <FieldLabel>
          <span className="visually-hidden">{mailbox.address} </span>May be used from AI programs
        </FieldLabel>
        <FieldDescription>{mailboxAIText(mailbox, domainAllowed)}</FieldDescription>
      </div>
    </Field>
  )
}
