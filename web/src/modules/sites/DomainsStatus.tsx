import { Button } from '@ui-sdk/react/button'
import { toast } from '@ui-sdk/react/toast'
import { errorMessage, getDomainStatuses, pointDomain, type ChangedRecord, type DomainStatus } from '../../shared/api/index.ts'
import {
  foundText,
  pointedMessage,
  PointHelp,
  statusAction,
  statusText,
  statusTone,
} from '../../shared/domains/index.ts'
import { useMutation, useQuery } from '../../shared/query/index.ts'
import { StatusBadge } from '../../shared/ui/index.ts'

type RowProps = {
  status: DomainStatus
  /** Points the domain to this server; answers the records that changed. A failure shows its own toast. */
  pointToServer: (domain: string) => Promise<ChangedRecord[]>
  onPointed: () => Promise<unknown>
}

function DomainRow({ status, pointToServer, onPointed }: RowProps) {
  const action = statusAction(status)

  async function point() {
    const changed = await pointToServer(status.domain).catch(() => undefined)
    if (changed) toast.success(pointedMessage(status.domain, changed, status.zone?.zone))
    await onPointed()
  }

  return (
    <li className="domain-status-row">
      <div className="domain-status-main">
        <a className="inline-link domain-status-name" href={`https://${status.domain}`} target="_blank" rel="noreferrer noopener">
          {status.domain}
          <span className="visually-hidden">(opens in a new tab)</span>
        </a>
        <StatusBadge tone={statusTone(status)}>{statusText(status)}</StatusBadge>
        {foundText(status) ? <span className="muted domain-status-found">{foundText(status)}</span> : null}
      </div>
      {action === 'point' ? (
        <Button pendingAnnouncement="Pointing" onClick={point}>
          Point to this server<span className="visually-hidden"> for {status.domain}</span>
        </Button>
      ) : null}
      {action === 'manual' ? <PointHelp domains={[status.domain]} /> : null}
    </li>
  )
}

export function DomainsStatus({ siteName, domains }: { siteName: string; domains: string[] }) {
  // The domains are part of the key so a changed list is checked from scratch instead of showing the old rows.
  const statuses = useQuery({
    queryKey: ['sites', siteName, 'domain-status', domains.join(',')],
    queryFn: () => getDomainStatuses(siteName),
    // Looks the domains up in DNS.
    meta: { slow: true },
  })
  const point = useMutation({ mutationFn: (domain: string) => pointDomain(siteName, domain), meta: { errorToast: true } })

  if (statuses.status === 'pending') {
    return (
      <>
        <ul className="chip-list" aria-label="Site domains">
          {domains.map((domain) => (
            <li key={domain}>{domain}</li>
          ))}
        </ul>
        <p className="muted domain-status-note">Checking where your domains point…</p>
      </>
    )
  }
  if (statuses.status === 'error') {
    return (
      <>
        <ul className="chip-list" aria-label="Site domains">
          {domains.map((domain) => (
            <li key={domain}>{domain}</li>
          ))}
        </ul>
        <p className="muted domain-status-note">
          Couldn't check where your domains point. {errorMessage(statuses.error)}{' '}
          <Button onClick={() => statuses.refetch()}>Try again</Button>
        </p>
      </>
    )
  }

  const canPoint = statuses.data.some((status) => statusAction(status) === 'point')
  return (
    <>
      <ul className="domain-status-list" aria-label="Site domains">
        {statuses.data.map((status) => (
          <DomainRow
            key={status.domain}
            status={status}
            pointToServer={point.mutateAsync}
            onPointed={() => statuses.refetch()}
          />
        ))}
      </ul>
      {canPoint ? (
        <p className="muted domain-status-note">
          After you point a domain, it can take a few minutes until visitors reach the site there.
        </p>
      ) : null}
    </>
  )
}
