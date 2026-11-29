import { Button } from '@ui-sdk/react/button'
import { toast } from '@ui-sdk/react/toast'
import { useState } from 'react'
import { dnsConnectionsKey, dnsZonesKey, ownConnections, type Connection, type Zone } from '../../shared/dns/index.ts'
import { ADD, AREA } from '../../shared/areas/index.ts'
import { usePageTitle } from '../../shared/hooks/index.ts'
import { useMutation, useQuery } from '../../shared/query/index.ts'
import { clearQuery, navigate, prefilledDomain, settingsHref, useSearchParams } from '../../shared/routing/index.ts'
import { useSession } from '../../shared/session/index.ts'
import { PageHeader } from '../../shared/ui/index.ts'
import type { ModuleProps } from '../types.ts'
import { AddDomainDialog } from './AddDomainDialog.tsx'
import { addDomain, adoptZone, createZone, listConnections, listZones } from './api.ts'
import { describeZones, parseConnectionId } from './zones.ts'
import { ZonePage } from './ZonePage.tsx'
import { ZonesSection } from './ZonesSection.tsx'

function Overview() {
  const { user } = useSession()
  const connections = useQuery({ queryKey: dnsConnectionsKey, queryFn: listConnections })
  // Slow: the zones come from the DNS providers.
  const zones = useQuery({ queryKey: dnsZonesKey, queryFn: listZones, meta: { slow: true } })
  const query = useSearchParams()
  const [adding, setAdding] = useState(false)
  const adoptDomain = useMutation({ mutationFn: (zone: Zone) => adoptZone(zone.connection_id, zone.name) })
  const createDomain = useMutation({
    mutationFn: ({ connection, name }: { connection: Connection; name: string }) => createZone(connection.id, name),
  })
  const addElsewhere = useMutation({ mutationFn: addDomain })
  usePageTitle(AREA.dns)

  const accounts = connections.status === 'success' ? ownConnections(connections.data, user) : null
  const open = adding || query.has('add')
  // Like every list: the header offers adding once the list has loaded, unless the empty state does.
  const view = zones.status === 'success' ? describeZones(zones.data) : null
  const hasDomains = view !== null && (view.rows.length > 0 || view.notices.length > 0)

  function close() {
    setAdding(false)
    clearQuery()
  }

  async function adopt(zone: Zone) {
    const adopted = await adoptDomain.mutateAsync(zone)
    close()
    toast.success(`${adopted.name} is now managed here.`)
    navigate('dns', adopted.connection_id, adopted.name)
  }

  async function create(connection: Connection, name: string): Promise<Zone> {
    const zone = await createDomain.mutateAsync({ connection, name })
    toast.success(`${zone.name} was added to ${connection.name}.`)
    return zone
  }

  async function useElsewhere(name: string) {
    const added = await addElsewhere.mutateAsync(name)
    close()
    toast.success(`${added.name} was added. Its DNS records stay where you manage them now.`)
    navigate('d', added.name)
  }

  return (
    <>
      <PageHeader
        title={AREA.dns}
        description="Manage the DNS records of your domains, so visitors reach your sites and your email keeps working."
        actions={
          hasDomains ? (
            <Button data-variant="solid" onClick={() => setAdding(true)}>
              {ADD.domain}
            </Button>
          ) : null
        }
      />
      <ZonesSection zones={zones} hasAccounts={accounts === null || accounts.length > 0} onAdd={() => setAdding(true)} />
      <p className="muted dns-accounts-note">
        The accounts at your DNS provider are connected under <a href={settingsHref('services')}>Settings</a>.
      </p>
      <AddDomainDialog
        open={open}
        accounts={accounts}
        domain={prefilledDomain(query)}
        onOpenChange={(next) => {
          if (!next) close()
        }}
        onAdopt={adopt}
        onCreate={create}
        onElsewhere={useElsewhere}
      />
    </>
  )
}

export function DnsPage({ segments }: ModuleProps) {
  const [id, zone] = segments
  if (!id || !zone) return <Overview />
  return <ZonePage key={`${id}/${zone}`} connectionId={parseConnectionId(id)} zone={zone} />
}
