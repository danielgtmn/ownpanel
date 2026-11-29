import { Button } from '@ui-sdk/react/button'
import { toast } from '@ui-sdk/react/toast'
import { useMemo, useState } from 'react'
import {
  createRedirect,
  errorMessage,
  isSavedButNotApplied,
  saveSiteDomains,
  type RedirectInput,
} from '../../shared/api/index.ts'
import { DomainCheck } from '../../shared/domains/index.ts'
import {
  addressActions,
  checksOnLoad,
  collectAddresses,
  type Address,
  type AddressAction,
  type DomainSources,
  type Family,
  type SourceSite,
} from '../../shared/families/index.ts'
import { useMutation, useQuery } from '../../shared/query/index.ts'
import { RedirectDialog } from '../../shared/redirects/index.ts'
import { hrefFor, hrefWithQuery, newSiteHref } from '../../shared/routing/index.ts'
import { Section, StatusBadge } from '../../shared/ui/index.ts'
import { AddToSiteDialog } from './AddToSiteDialog.tsx'
import { UseAddressDialog, type UseTarget } from './UseAddressDialog.tsx'
import { loadZoneRecords } from './data.ts'

function AddressUse({ address, domain }: { address: Address; domain: string }) {
  if (address.wildcard) return <p className="muted address-use">Answers for every subdomain without its own entry</p>
  const use = address.use
  if (use.kind === 'site') {
    return (
      <p className="address-use">
        <span>
          Website <a href={hrefFor('sites', use.site)}>{use.site}</a>
        </span>
        <StatusBadge tone={use.live ? 'positive' : 'warning'}>{use.live ? 'Live' : 'No content yet'}</StatusBadge>
      </p>
    )
  }
  if (use.kind === 'redirect') {
    return (
      <p className="address-use">
        <span>
          Redirects to <a href={hrefWithQuery(['redirects'], { family: domain })}>{use.target}</a>
        </span>
      </p>
    )
  }
  if (use.kind === 'mail-setup') {
    const purpose = use.program === 'outlook' ? 'Lets Outlook set itself up' : 'Lets mail programs set themselves up'
    return (
      <p className="address-use">
        <span>
          {purpose}
          {use.mailHere ? (
            <>
              {' for '}
              <a href={hrefFor('mail', use.domain)}>e-mail of {use.domain}</a>
            </>
          ) : null}
        </span>
      </p>
    )
  }
  return <p className="muted address-use">Not used</p>
}

type RowProps = {
  address: Address
  domain: string
  usable: boolean
  checked: boolean
  onUse: (host: string) => void
}

function AddressRow({ address, domain, usable, checked, onUse }: RowProps) {
  const { host } = address
  return (
    <li className="record-row address-row">
      <div className="address-main">
        <h3 className="address-host">{host}</h3>
        <AddressUse address={address} domain={domain} />
        {checked ? <DomainCheck domain={host} /> : null}
      </div>
      {usable ? (
        <div className="record-actions">
          <Button onClick={() => onUse(host)}>
            Set up<span className="visually-hidden"> {host}</span>
          </Button>
        </div>
      ) : null}
    </li>
  )
}

export function AddressesSection({ family, sources }: { family: Family; sources: DomainSources }) {
  const zoneKey = family.zones.map((zone) => `${zone.connectionId}/${zone.name}`).join(',')
  const records = useQuery({
    queryKey: ['zone-records', zoneKey],
    queryFn: () => loadZoneRecords(family.zones),
    meta: { slow: true },
  })
  const zones = records.status === 'success' ? records.data.zones : undefined
  const addresses = useMemo(() => collectAddresses(family.domain, sources, zones), [family.domain, sources, zones])
  const [redirectHost, setRedirectHost] = useState<string | null>(null)
  const [siteHost, setSiteHost] = useState<string | null>(null)
  const [useTarget, setUseTarget] = useState<UseTarget | null>(null)
  const addRedirect = useMutation({ mutationFn: createRedirect })
  const addAddressToSite = useMutation({
    mutationFn: ({ site, host }: { site: SourceSite; host: string }) => saveSiteDomains(site.name, [...site.domains, host]),
  })
  const siteCount = sources.sites.length
  const newActions = addressActions({ host: '', wildcard: false, use: { kind: 'none' } }, siteCount)

  function act(action: AddressAction, host: string) {
    setUseTarget(null)
    if (action === 'add-website') window.location.hash = newSiteHref(host)
    else if (action === 'add-redirect') setRedirectHost(host)
    else setSiteHost(host)
  }

  async function saveRedirect(input: RedirectInput) {
    try {
      await addRedirect.mutateAsync(input)
      toast.success(`${input.source_domain} now redirects to ${input.target}.`)
    } catch (error) {
      if (!isSavedButNotApplied(error)) throw error
      toast.warning(errorMessage(error))
    }
    setRedirectHost(null)
  }

  async function addToSite(site: SourceSite, host: string) {
    try {
      await addAddressToSite.mutateAsync({ site, host })
      toast.success(`${host} now shows the website ${site.name}.`)
    } catch (error) {
      if (!isSavedButNotApplied(error)) throw error
      toast.warning(errorMessage(error))
    }
    setSiteHost(null)
  }

  return (
    <Section
      title="Addresses"
      description={`Every address under ${family.domain} and what visitors see there.`}
      actions={<Button onClick={() => setUseTarget({ kind: 'subdomain' })}>Add subdomain</Button>}
    >
      <ul className="record-list" aria-label={`Addresses of ${family.domain}`}>
        {addresses.map((address) => (
          <AddressRow
            key={address.host}
            address={address}
            domain={family.domain}
            usable={addressActions(address, siteCount).length > 0}
            checked={checksOnLoad(address)}
            onUse={(host) => setUseTarget({ kind: 'existing', host })}
          />
        ))}
      </ul>
      {records.status === 'pending' && family.zones.length > 0 ? (
        <p className="muted">Looking for more addresses in your DNS records…</p>
      ) : null}
      {records.status === 'success' && records.data.failed.length > 0 ? (
        <p className="muted">
          Couldn't read the DNS records of {records.data.failed.join(', ')}, so addresses that exist only there are
          missing. <Button onClick={() => records.refetch()}>Try again</Button>
        </p>
      ) : null}
      <UseAddressDialog
        target={useTarget}
        onOpenChange={(open) => {
          if (!open) setUseTarget(null)
        }}
        domain={family.domain}
        addresses={addresses}
        actions={newActions}
        onChoose={act}
      />
      <RedirectDialog
        open={redirectHost !== null}
        onOpenChange={(open) => {
          if (!open) setRedirectHost(null)
        }}
        kind="domain"
        existing={null}
        domains={[]}
        initialDomain={redirectHost ?? undefined}
        onSubmit={saveRedirect}
      />
      <AddToSiteDialog
        host={siteHost}
        sites={[...sources.sites].sort((a, b) => a.name.localeCompare(b.name))}
        onOpenChange={(open) => {
          if (!open) setSiteHost(null)
        }}
        onSubmit={addToSite}
      />
    </Section>
  )
}
