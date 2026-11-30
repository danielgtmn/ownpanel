import { Button } from '@ui-sdk/react/button'
import { Dialog, DialogBackdrop, DialogClose, DialogContent, DialogDescription, DialogTitle } from '@ui-sdk/react/dialog'
import { Field, FieldDescription, FieldLabel } from '@ui-sdk/react/field'
import { Input } from '@ui-sdk/react/input'
import { copyText } from '../../shared/ui/index.ts'

export type ShownPassword = {
  name: string
  password: string
  address: string
  // The connection address from outside, while the database is reachable from there.
  outsideAddress?: string
  isNew: boolean
  problems?: string[]
}

type Props = {
  shown: ShownPassword | null
  onClose: () => void
}

/** The password of a database, shown once: after adding it or making a new password. */
export function PasswordDialog({ shown, onClose }: Props) {
  return (
    <Dialog
      open={shown !== null}
      onOpenChange={(next, details) => {
        if (next) return
        if (details.reason === 'outside-press') {
          details.cancel()
          return
        }
        onClose()
      }}
    >
      <DialogBackdrop />
      <DialogContent>
        <div className="dialog-head">
          <DialogTitle>{shown?.isNew ? 'The password of your new database' : 'The new password'}</DialogTitle>
          <DialogDescription>
            Copy the password of “{shown?.name}” now if you need it outside the panel. It will not be shown again.
            Linked apps get it by themselves.
          </DialogDescription>
        </div>
        <div className="form">
          <Field name="password">
            <FieldLabel>Password</FieldLabel>
            <Input readOnly value={shown?.password ?? ''} spellCheck={false} autoComplete="off" onFocus={(e) => e.currentTarget.select()} />
          </Field>
          <Field name="address">
            <FieldLabel>Connection address with the password</FieldLabel>
            <Input readOnly value={shown?.address ?? ''} spellCheck={false} autoComplete="off" onFocus={(e) => e.currentTarget.select()} />
            <FieldDescription>For apps on this server that are linked to the database.</FieldDescription>
          </Field>
          {shown?.outsideAddress ? (
            <Field name="outside-address">
              <FieldLabel>Connection address from outside with the password</FieldLabel>
              <Input readOnly value={shown.outsideAddress} spellCheck={false} autoComplete="off" onFocus={(e) => e.currentTarget.select()} />
              <FieldDescription>For programs elsewhere, with the certificate authority saved next to them.</FieldDescription>
            </Field>
          ) : null}
          {shown?.problems?.map((p) => (
            <p key={p} className="form-error" role="alert">
              {p}
            </p>
          ))}
          <div className="form-actions">
            <Button onClick={() => shown && copyText(shown.password)}>Copy password</Button>
            <DialogClose data-variant="solid">I've saved it</DialogClose>
          </div>
        </div>
      </DialogContent>
    </Dialog>
  )
}
