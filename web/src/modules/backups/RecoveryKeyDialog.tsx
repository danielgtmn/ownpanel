import { Button } from '@ui-sdk/react/button'
import { Checkbox, CheckboxIndicator } from '@ui-sdk/react/checkbox'
import { Dialog, DialogBackdrop, DialogContent, DialogDescription, DialogTitle } from '@ui-sdk/react/dialog'
import { Field, FieldLabel } from '@ui-sdk/react/field'
import { useEffect, useState } from 'react'
import { copyText } from '../../shared/ui/index.ts'
import { recoveryKeyGroups } from './rules.ts'

type RecoveryKeyDialogProps = {
  recoveryKey: string | null
  serverName: string
  onDone: () => void
}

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

function RecoveryKeyContent({ recoveryKey, serverName, onDone }: { recoveryKey: string; serverName: string; onDone: () => void }) {
  const [saved, setSaved] = useState(false)

  // Leaving the page would lose the key for good.
  useEffect(() => {
    if (saved) return
    const warn = (event: BeforeUnloadEvent) => event.preventDefault()
    window.addEventListener('beforeunload', warn)
    return () => window.removeEventListener('beforeunload', warn)
  }, [saved])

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
          This is the only time it is shown. Keep it somewhere other than this server, like a password manager or a
          printout in a safe place. Letters and digits are enough: dashes and upper or lower case don't matter.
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
      <div className="form-actions">
        <Button data-variant="solid" disabled={!saved} onClick={onDone}>
          Done
        </Button>
      </div>
    </>
  )
}

export function RecoveryKeyDialog({ recoveryKey, serverName, onDone }: RecoveryKeyDialogProps) {
  return (
    <Dialog
      open={recoveryKey !== null}
      onOpenChange={(next, details) => {
        // Only "Done" closes it, after the person confirmed they saved the key.
        if (!next) details.cancel()
      }}
    >
      <DialogBackdrop />
      <DialogContent className="recovery-key-dialog">
        {recoveryKey ? <RecoveryKeyContent recoveryKey={recoveryKey} serverName={serverName} onDone={onDone} /> : null}
      </DialogContent>
    </Dialog>
  )
}
