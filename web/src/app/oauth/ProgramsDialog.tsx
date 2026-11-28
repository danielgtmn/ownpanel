import { confirm } from '@ui-sdk/react/alert-dialog'
import { Button } from '@ui-sdk/react/button'
import { DialogClose } from '@ui-sdk/react/dialog'
import { toast } from '@ui-sdk/react/toast'
import { useEffect, useState } from 'react'
import { ApiError, errorMessage } from '../../shared/api/index.ts'
import { formatDate, isoTimestamp } from '../../shared/format/index.ts'
import { FormDialog, LoadingState } from '../../shared/ui/index.ts'
import { disconnect, hostOf, listConnections, type Connection } from './oauth.ts'
import './oauth.css'

type ProgramsDialogProps = {
  open: boolean
  onOpenChange: (open: boolean) => void
}

// The programs the person let use the panel on their behalf, each with a way to take access back.
export function ProgramsDialog({ open, onOpenChange }: ProgramsDialogProps) {
  return (
    <FormDialog
      open={open}
      onOpenChange={onOpenChange}
      title="Connected programs"
      description="Programs you allowed to use ownpanel as you, for example an assistant that publishes your sites."
    >
      <ProgramsList />
    </FormDialog>
  )
}

type State =
  | { kind: 'loading' }
  | { kind: 'failed'; message: string }
  | { kind: 'unavailable' }
  | { kind: 'ready'; list: Connection[] }

function ProgramsList() {
  const [state, setState] = useState<State>({ kind: 'loading' })
  // Counts up to read the list again.
  const [version, setVersion] = useState(0)

  useEffect(() => {
    let current = true
    listConnections().then(
      (list) => current && setState({ kind: 'ready', list }),
      (caught: unknown) =>
        current &&
        setState(
          // Without its own domain the panel can't be connected to.
          caught instanceof ApiError && caught.status === 404
            ? { kind: 'unavailable' }
            : { kind: 'failed', message: errorMessage(caught) },
        ),
    )
    return () => {
      current = false
    }
  }, [version])

  async function remove(connection: Connection) {
    const name = connection.client.client_name || 'this program'
    const yes = await confirm({
      title: `Disconnect ${name}?`,
      description: `${name} can no longer use ownpanel as you. To use it again, connect it again from the program.`,
      confirmLabel: 'Disconnect',
      cancelLabel: 'Cancel',
    })
    if (!yes) return
    try {
      await disconnect(connection.client.client_id)
      toast.success(`${name} was disconnected.`)
    } catch (caught) {
      toast.error(errorMessage(caught))
    }
    setVersion((v) => v + 1)
  }

  return (
    <div className="form">
      {state.kind === 'loading' ? <LoadingState label="Loading…" /> : null}
      {state.kind === 'failed' ? (
        <p className="form-error" role="alert">
          {state.message}
        </p>
      ) : null}
      {state.kind === 'unavailable' ? (
        <p className="muted">
          Programs can connect once the panel has its own domain. An administrator sets it under Settings.
        </p>
      ) : null}
      {state.kind === 'ready' && state.list.length === 0 ? (
        <p className="muted">No programs are connected. A program asks for access when you connect it.</p>
      ) : null}
      {state.kind === 'ready' && state.list.length > 0 ? (
        <ul className="programs-list" aria-label="Connected programs">
          {state.list.map((connection) => {
            const host = connection.client.kind === 'metadata' ? hostOf(connection.client.client_id) : ''
            return (
              <li key={connection.client.client_id}>
                <div>
                  <p>
                    <strong>{connection.client.client_name || 'Unnamed program'}</strong>
                    {host ? <span className="muted"> · {host}</span> : null}
                  </p>
                  <p className="muted">
                    Connected <time dateTime={isoTimestamp(connection.created_at)}>{formatDate(connection.created_at)}</time>
                  </p>
                </div>
                <Button data-variant="destructive" pendingAnnouncement="Disconnecting" onClick={() => remove(connection)}>
                  Disconnect<span className="visually-hidden"> {connection.client.client_name}</span>
                </Button>
              </li>
            )
          })}
        </ul>
      ) : null}
      <div className="form-actions">
        <DialogClose>Close</DialogClose>
      </div>
    </div>
  )
}
