import { Button } from '@ui-sdk/react/button'
import { toast } from '@ui-sdk/react/toast'
import { errorMessage, getDomainStatus, pointAnyDomain } from '../api/index.ts'
import { useMutation, useQuery } from '../query/index.ts'
import { StatusBadge } from '../ui/index.ts'
import { PointHelp } from './PointHelp.tsx'
import { domainCheckKey } from './queries.ts'
import { foundText, pointedMessage, statusAction, statusText, statusTone } from './status.ts'

export function DomainCheck({ domain }: { domain: string }) {
  // Looks the domain up in DNS: changes don't wait for it.
  const status = useQuery({ queryKey: domainCheckKey(domain), queryFn: () => getDomainStatus(domain), meta: { slow: true } })
  const pointToServer = useMutation({ mutationFn: () => pointAnyDomain(domain), meta: { errorToast: true } })

  if (status.status === 'pending') return <p className="muted domain-check">Checking where {domain} points…</p>
  if (status.status === 'error') {
    return (
      <p className="muted domain-check">
        Couldn't check where {domain} points. {errorMessage(status.error)}{' '}
        <Button onClick={() => status.refetch()}>
          Try again<span className="visually-hidden"> for {domain}</span>
        </Button>
      </p>
    )
  }

  const current = status.data
  const action = statusAction(current)

  async function point() {
    // A failure shows its own toast (meta.errorToast): undefined then.
    const changed = await pointToServer.mutateAsync().catch(() => undefined)
    if (changed) toast.success(pointedMessage(domain, changed, current.zone?.zone))
    await status.refetch()
  }

  return (
    <div className="domain-check">
      <div className="domain-check-row">
        <StatusBadge tone={statusTone(current)}>{statusText(current)}</StatusBadge>
        {action === 'point' ? (
          <Button pendingAnnouncement="Pointing" onClick={point}>
            Point to this server<span className="visually-hidden"> for {domain}</span>
          </Button>
        ) : null}
        {action === 'manual' ? <PointHelp domains={[domain]} /> : null}
      </div>
      {foundText(current) ? <p className="muted domain-check-found">{foundText(current)}</p> : null}
    </div>
  )
}
