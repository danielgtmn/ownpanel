import { Button } from '@ui-sdk/react/button'
import { Checkbox, CheckboxIndicator } from '@ui-sdk/react/checkbox'
import { Dialog, DialogBackdrop, DialogContent, DialogDescription, DialogTitle } from '@ui-sdk/react/dialog'
import { Field, FieldLabel } from '@ui-sdk/react/field'
import { toast } from '@ui-sdk/react/toast'
import { useEffect, useState } from 'react'
import { useMutation } from '../query/index.ts'
import { replaceHash } from '../routing/index.ts'
import { copyText } from '../ui/index.ts'
import { finishRecoveryKey, getRecoveryKey, hashWhileKeyPending, recoveryKeyGroups, usePendingRecoveryKey } from './recoveryKey.ts'

export function RecoveryKeyView({ recoveryKey }: { recoveryKey: string }) {
  const groups = recoveryKeyGroups(recoveryKey)
  return (
    <ol className="recovery-key" aria-label="Recovery key">
      {groups.map((group, index) => (
        <li key={`${index}-${group}`}>{group}</li>
      ))}
    </ol>
  )
}

function RecoveryKeyContent({ recoveryKey, serverName }: { recoveryKey: string; serverName: string }) {
  const [saved, setSaved] = useState(false)
  const [problem, setProblem] = useState<string | null>(null)
  const confirmSaved = useMutation({ mutationFn: finishRecoveryKey })

  async function done() {
    setProblem(null)
    const result = await confirmSaved.mutateAsync()
    if (result.ok) toast.success('Backups are set up. The first one runs at the next scheduled time, or start one now.')
    else if (result.signedOut) toast.info('Sign in again to finish setting up backups. The recovery key is shown again then.')
    else setProblem(result.message)
  }

  return (
    <>
      <div className="dialog-head">
        <DialogTitle>Write down your recovery key</DialogTitle>
        <DialogDescription>
          Your backups are locked with this key. If this server is ever lost, you need it to get your sites, e-mail and
          settings back. Without it, nobody can open the backups, not even you.
        </DialogDescription>
      </div>
      <div className="recovery-key-print">
        <p className="recovery-key-print-title">Recovery key for the backups of {serverName}</p>
        <RecoveryKeyView recoveryKey={recoveryKey} />
        <p className="muted recovery-key-note">
          Once you confirm you saved it, it is never shown again. Keep it somewhere other than this server, like a
          password manager or a printout in a safe place. Letters and digits are enough: dashes and upper or lower case
          don't matter.
        </p>
      </div>
      <div className="recovery-key-actions">
        <Button onClick={() => void copyText(recoveryKey)}>Copy</Button>
        <Button onClick={() => window.print()}>Print</Button>
      </div>
      <Field className="recovery-key-confirm">
        <Checkbox checked={saved} onCheckedChange={(next) => setSaved(next === true)}>
          <CheckboxIndicator />
        </Checkbox>
        <FieldLabel>I saved the recovery key somewhere other than this server</FieldLabel>
      </Field>
      {problem ? (
        <p className="form-error" role="alert">
          {problem}
        </p>
      ) : null}
      <div className="form-actions">
        <Button data-variant="solid" disabled={!saved} pendingAnnouncement="Saving" onClick={done}>
          Done
        </Button>
      </div>
    </>
  )
}

// Shows a new recovery key over whatever is on screen until the person
// confirms they saved it. The shell renders it once, above the pages.
export function PendingRecoveryKey({ serverName }: { serverName: string }) {
  const recoveryKey = usePendingRecoveryKey()
  const pending = recoveryKey !== null

  // Going back or following a link would leave the page that shows the key:
  // the address goes straight back to it. Reloading or closing the tab asks first.
  useEffect(() => {
    if (!pending) return
    const stay = () => {
      const back = hashWhileKeyPending(window.location.hash)
      if (back !== null) replaceHash(back)
    }
    const warn = (event: BeforeUnloadEvent) => {
      // Asked at the moment of leaving: right after Done the page may reload for a newer panel version.
      if (getRecoveryKey() !== null) event.preventDefault()
    }
    stay()
    window.addEventListener('hashchange', stay)
    window.addEventListener('beforeunload', warn)
    return () => {
      window.removeEventListener('hashchange', stay)
      window.removeEventListener('beforeunload', warn)
    }
  }, [pending])

  return (
    <Dialog
      open={pending}
      onOpenChange={(next, details) => {
        // Only "Done" closes it, after the person confirmed they saved the key.
        if (!next) details.cancel()
      }}
    >
      <DialogBackdrop />
      <DialogContent className="recovery-key-dialog">
        {recoveryKey ? <RecoveryKeyContent key={recoveryKey} recoveryKey={recoveryKey} serverName={serverName} /> : null}
      </DialogContent>
    </Dialog>
  )
}
