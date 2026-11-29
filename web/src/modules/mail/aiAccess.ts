import { toast } from '@ui-sdk/react/toast'
import { errorMessage, isSavedButNotApplied } from '../../shared/api/index.ts'
import type { MailDomain, Mailbox } from './types.ts'

// Older panels don't send may_use_ai: then it is allowed, as on a new panel.
export const mayUseAI = (item: Pick<Mailbox | MailDomain, 'may_use_ai'>) => item.may_use_ai !== false

// The line under the mailbox's switch: what the switch does, or why it has no effect now.
export function mailboxAIText(mailbox: Pick<Mailbox, 'kind' | 'domain'>, domainAllowed: boolean): string {
  if (!domainAllowed) return `Turned off for every mailbox of ${mailbox.domain}.`
  return mailbox.kind === 'shared'
    ? "Programs such as AI assistants of the people with access can read and organise this mailbox's mail."
    : "Programs such as AI assistants can read and organise this mailbox's mail with an app password."
}

// changeAIAccess saves the switch, says so and reloads, also when it failed. save sends the change;
// components pass their mutation.
export async function changeAIAccess(
  name: string,
  allowed: boolean,
  save: (allowed: boolean) => Promise<unknown>,
  onChanged: () => Promise<void> | void,
): Promise<void> {
  try {
    await save(allowed)
    toast.success(
      allowed ? `AI programs may use ${name} again.` : `AI programs can no longer use ${name}.`,
    )
  } catch (error) {
    if (isSavedButNotApplied(error)) toast.warning(errorMessage(error))
    else toast.error(errorMessage(error))
  }
  await onChanged()
}
