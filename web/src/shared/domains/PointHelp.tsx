import { Button } from '@ui-sdk/react/button'
import { DialogClose } from '@ui-sdk/react/dialog'
import { useState } from 'react'
import { connectAccountHref } from '../routing/index.ts'
import { FormDialog } from '../ui/index.ts'
import { ServerAddresses } from './ServerAddresses.tsx'

/** A button that explains, in a dialog, how to point domains that aren't managed here to this server. */
export function PointHelp({ domains }: { domains: string[] }) {
  const [open, setOpen] = useState(false)
  const one = domains.length === 1 ? domains[0] : null
  return (
    <>
      <Button onClick={() => setOpen(true)}>
        {one ? 'How to point it here' : 'How to point them here'}
        <span className="visually-hidden"> for {domains.join(', ')}</span>
      </Button>
      <FormDialog
        open={open}
        onOpenChange={setOpen}
        title={one ? `Point ${one} here` : 'Point your domains here'}
        description={`${one ?? domains.join(', ')} ${one ? "isn't" : "aren't"} managed from here.`}
      >
        <div className="form">
          <p>
            <a href={connectAccountHref()} onClick={() => setOpen(false)}>
              Connect the account
            </a>{' '}
            at the company that manages {one ? 'it' : 'them'} to let the panel point {one ? 'it' : 'them'} here. Or
            point {one ? 'it' : 'them'} to these addresses yourself, at that company:
          </p>
          <ServerAddresses />
          <div className="form-actions">
            <DialogClose>Close</DialogClose>
          </div>
        </div>
      </FormDialog>
    </>
  )
}
