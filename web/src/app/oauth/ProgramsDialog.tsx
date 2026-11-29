import { confirm } from '@ui-sdk/react/alert-dialog'
import { Button } from '@ui-sdk/react/button'
import { DialogClose } from '@ui-sdk/react/dialog'
import { toast } from '@ui-sdk/react/toast'
import { ApiError, errorMessage } from '../../shared/api/index.ts'
import { formatDate, isoTimestamp } from '../../shared/format/index.ts'
import { useMutation, useQuery } from '../../shared/query/index.ts'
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

function ProgramsList() {
  const programs = useQuery({ queryKey: ['oauth', 'connections'], queryFn: listConnections })
  // Without its own domain the panel can't be connected to.
  const unavailable = programs.error instanceof ApiError && programs.error.status === 404
  const list = programs.status === 'success' ? programs.data : null
  const disconnectProgram = useMutation({ mutationFn: disconnect })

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
      await disconnectProgram.mutateAsync(connection.client.client_id)
      toast.success(`${name} was disconnected.`)
    } catch (caught) {
      toast.error(errorMessage(caught))
    }
    // A program that was already disconnected fails without changing anything: show the list as it is now.
    await programs.refetch()
  }

  return (
    <div className="form">
      {programs.status === 'pending' ? <LoadingState label="Loading…" /> : null}
      {programs.status === 'error' && !unavailable ? (
        <p className="form-error" role="alert">
          {errorMessage(programs.error)}
        </p>
      ) : null}
      {unavailable ? (
        <p className="muted">
          Programs can connect once the panel has its own domain. An administrator sets it under Settings.
        </p>
      ) : null}
      {list && list.length === 0 ? (
        <p className="muted">No programs are connected. A program asks for access when you connect it.</p>
      ) : null}
      {list && list.length > 0 ? (
        <ul className="programs-list" aria-label="Connected programs">
          {list.map((connection) => {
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
