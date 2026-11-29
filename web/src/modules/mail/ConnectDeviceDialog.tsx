import { Button } from '@ui-sdk/react/button'
import { DialogClose } from '@ui-sdk/react/dialog'
import { useId } from 'react'
import { useQuery } from '../../shared/query/index.ts'
import { copyText, FormDialog, LoadingState } from '../../shared/ui/index.ts'
import { appleProfileHref, getMailStatus } from './api.ts'
import { mailKeys } from './queries.ts'
import { clientRows } from './rules.ts'
import type { MailClientSettings, Mailbox } from './types.ts'

// The settings a mail program asks for, each with a Copy button where there is something to copy.
export function ClientSettingsList({ client, address }: { client: MailClientSettings; address?: string }) {
  return (
    <dl className="mail-client">
      {clientRows(client, address).map((row) => (
        <div key={row.label}>
          <dt>{row.label}</dt>
          <dd>
            {row.copy ? <code>{row.value}</code> : <span>{row.value}</span>}
            {row.copy ? (
              <Button className="copy-button" onClick={() => copyText(row.value)}>
                Copy<span className="visually-hidden"> {row.copy}</span>
              </Button>
            ) : null}
          </dd>
        </div>
      ))}
    </dl>
  )
}

export function ConnectSteps({ mailbox, active }: { mailbox: Mailbox; active: boolean }) {
  const appleId = useId()
  const otherId = useId()
  // The mail service's own state: changes don't wait for it.
  const status = useQuery({ queryKey: mailKeys.status, queryFn: getMailStatus, meta: { slow: true } })
  if (status.status === 'pending') return <LoadingState label="Loading the settings…" />
  const client = status.status === 'success' ? status.data.client : null
  return (
    <div className="form mail-connect">
      {active ? null : (
        <p className="notice">Works once {mailbox.domain} receives mail here. You can set up the device already.</p>
      )}
      {client && !client.server ? (
        <p className="notice">Devices can't connect yet: the mail server has no name.</p>
      ) : null}
      <section className="mail-connect-step" aria-labelledby={appleId}>
        <h3 id={appleId}>iPhone, iPad or Mac</h3>
        <p className="muted">Open the file on the device and install it. It asks for the mailbox's password.</p>
        <div>
          <Button render={<a className="mail-download" href={appleProfileHref(mailbox.id)} download />}>
            Download setup<span className="visually-hidden"> for {mailbox.address}</span>
          </Button>
        </div>
      </section>
      <section className="mail-connect-step" aria-labelledby={otherId}>
        <h3 id={otherId}>Other phones and mail programs</h3>
        <p className="muted">
          Most set themselves up from the address and password. If one asks for more, enter these.
        </p>
        {client?.server ? <ClientSettingsList client={client} address={mailbox.address} /> : null}
      </section>
      {mailbox.app_passwords_only ? (
        <p className="muted">
          This mailbox signs in with app passwords only: create one per device under More, App passwords.
        </p>
      ) : null}
      <div className="form-actions">
        <DialogClose>Done</DialogClose>
      </div>
    </div>
  )
}

type Props = {
  mailbox: Mailbox | null
  active: boolean
  onClose: () => void
  // Shown right after the mailbox was created: says so in the title.
  created?: boolean
}

export function ConnectDeviceDialog({ mailbox, active, onClose, created }: Props) {
  return (
    <FormDialog
      open={mailbox !== null}
      onOpenChange={(open) => {
        if (!open) onClose()
      }}
      title={created && mailbox ? `${mailbox.address} is ready` : 'Connect a device'}
      description={
        created
          ? 'Next, connect a phone or mail program to read and send its mail.'
          : `Read and send the mail of ${mailbox?.address ?? 'the mailbox'} on a phone or in a mail program.`
      }
    >
      {mailbox ? <ConnectSteps mailbox={mailbox} active={active} /> : null}
    </FormDialog>
  )
}
