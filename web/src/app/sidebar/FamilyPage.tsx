import {
  attentionText,
  familyStatus,
  familySummary,
  findFamily,
  STATUS_TEXT,
  type DomainSources,
  type Family,
  type PointStates,
} from '../../shared/families/index.ts'
import { Button } from '@ui-sdk/react/button'
import { toast } from '@ui-sdk/react/toast'
import { errorMessage } from '../../shared/api/index.ts'
import {
  adoptZone,
  dnsAvailableZonesKey,
  dnsConnectionsKey,
  listAvailableZones,
  listConnections,
  ownConnections,
  removeAddedDomain,
  staysBecause,
  UsedBy,
  zonesNamed,
  type Zone,
} from '../../shared/dns/index.ts'
import { usePageTitle } from '../../shared/hooks/index.ts'
import { useMutation, useQuery, wentThrough } from '../../shared/query/index.ts'
import {
  addDomainHref,
  connectAccountHref,
  hrefFor,
  navigate,
  newMailHref,
  newRedirectHref,
  newSiteHref,
} from '../../shared/routing/index.ts'
import { useSession } from '../../shared/session/index.ts'
import { EmptyState, ErrorState, LoadingState, PageHeader, Section, StatusBadge } from '../../shared/ui/index.ts'
import { AddressesSection } from './AddressesSection.tsx'
import type { DomainData } from './useDomainData.ts'

// Offers to manage the domain's DNS here: from an account that has it, or by creating it at the provider.
function DnsOffer({ domain }: { domain: string }) {
  const { user } = useSession()
  const connections = useQuery({ queryKey: dnsConnectionsKey, queryFn: listConnections })
  const available = useQuery({ queryKey: dnsAvailableZonesKey, queryFn: listAvailableZones, meta: { slow: true } })
  const manageHere = useMutation({
    mutationFn: (zone: Zone) => adoptZone(zone.connection_id, zone.name),
    meta: { errorToast: true },
  })

  async function adopt(zone: Zone) {
    if (await wentThrough(manageHere.mutateAsync(zone))) {
      toast.success(`${zone.name} is now managed here.`)
      navigate('dns', zone.connection_id, zone.name)
    }
  }

  if (connections.status === 'error' || available.status === 'error') {
    const failed = [connections, available].filter((query) => query.status === 'error')
    return (
      <ErrorState
        title="Couldn't look at your accounts"
        message={errorMessage(failed[0].error)}
        onRetry={() => Promise.all(failed.map((query) => query.refetch()))}
      />
    )
  }
  if (connections.status === 'pending' || available.status === 'pending') {
    return <LoadingState label="Looking for the domain in your accounts…" />
  }
  const accounts = ownConnections(connections.data, user)
  const matches = zonesNamed(available.data.zones, domain)
  if (matches.length > 0) {
    return (
      <div className="offer">
        <p className="muted">
          {matches.length === 1
            ? `Your account ${matches[0].connection_name} has ${domain}, but it isn't managed here yet.`
            : `Several of your accounts have ${domain}, but it isn't managed here yet.`}
        </p>
        <div className="offer-actions">
          {matches.map((zone) => (
            <Button key={zone.connection_id} pendingAnnouncement="Adding" onClick={() => adopt(zone)}>
              Manage DNS here
              {matches.length > 1 ? ` from ${zone.connection_name}` : null}
            </Button>
          ))}
        </div>
      </div>
    )
  }
  if (accounts.length > 0) {
    return (
      <p className="muted">
        None of your connected accounts has {domain}, so its records are changed wherever you manage the domain.{' '}
        <a href={addDomainHref(domain)}>Create it in your account</a>
      </p>
    )
  }
  return (
    <p className="muted">
      Its records are changed wherever you manage the domain. To manage them here, connect the account that has it.{' '}
      <a href={connectAccountHref()}>Connect an account</a>
    </p>
  )
}

// The domains of the family the person added by hand, with a way to take each out of the panel again.
function AddedSection({ family, allHref }: { family: Family; allHref: string }) {
  const removeDomain = useMutation({ mutationFn: removeAddedDomain, meta: { errorToast: true } })

  async function remove(domain: string) {
    // A failure is already on screen as a toast (meta.errorToast).
    const removed = await removeDomain.mutateAsync(domain).catch(() => null)
    if (!removed) return
    const stays = staysBecause(removed)
    if (stays) {
      toast.info(`${removed.name} was removed from your list. ${stays}`)
      return
    }
    toast.success(`${removed.name} was removed from the panel.`)
    window.location.hash = allHref
  }

  return (
    <Section
      title="Added by you"
      description="Removing a domain only takes it out of the panel. Nothing changes where its DNS is managed."
    >
      <ul className="record-list" aria-label={`Domains you added under ${family.domain}`}>
        {family.added.map((domain) => (
          <li className="record-row family-row" key={domain}>
            <div className="family-row-head">
              <span className="family-row-name">{domain}</span>
              <Button pendingAnnouncement="Removing" onClick={() => remove(domain)}>
                Remove from the panel
              </Button>
            </div>
          </li>
        ))}
      </ul>
    </Section>
  )
}

type ContentProps = { family: Family; sources: DomainSources; states: PointStates; allHref: string }

function FamilyContent({ family, sources, states, allHref }: ContentProps) {
  const status = familyStatus(family, states)
  const tone = status === 'ok' ? 'positive' : status === 'attention' ? 'warning' : 'neutral'
  return (
    <>
      <PageHeader
        title={family.domain}
        description={familySummary(family)}
        meta={
          <>
            <StatusBadge tone={tone}>{STATUS_TEXT[status].charAt(0).toUpperCase() + STATUS_TEXT[status].slice(1)}</StatusBadge>
            {status === 'attention' ? <span className="muted">{attentionText(family, states)}</span> : null}
          </>
        }
      />
      <AddressesSection family={family} sources={sources} />
      <Section title="Sites" description={`Sites on ${family.domain} and its subdomains.`}>
        {family.sites.length === 0 ? (
          <p className="muted">
            No site uses this domain yet. <a href={newSiteHref(family.domain)}>Add a site</a> or{' '}
            <a href={newRedirectHref(family.domain)}>redirect it to another address</a>
          </p>
        ) : (
          <ul className="record-list" aria-label={`Sites on ${family.domain}`}>
            {family.sites.map((site) => (
              <li className="record-row family-row" key={site.name}>
                <div className="family-row-head">
                  <a className="family-row-name" href={hrefFor('sites', site.name)}>
                    {site.name}
                  </a>
                  <StatusBadge tone={site.live ? 'positive' : 'warning'}>{site.live ? 'Live' : 'No content yet'}</StatusBadge>
                </div>
                <p className="muted">
                  {site.otherFamilies.length > 0
                    ? `Here on ${site.domains.join(', ')}, and also on ${site.otherFamilies.join(', ')}.`
                    : site.domains.length > 0
                      ? `On ${site.domains.join(', ')}.`
                      : 'No address yet.'}
                </p>
              </li>
            ))}
          </ul>
        )}
      </Section>
      <Section title="E-mail" description={`Mailboxes and forwarding for addresses on ${family.domain} and its subdomains.`}>
        {family.mailDomains.length === 0 ? (
          <p className="muted">
            E-mail is not turned on for this domain. <a href={newMailHref(family.domain)}>Turn on e-mail</a>
          </p>
        ) : (
          <ul className="record-list" aria-label={`E-mail on ${family.domain}`}>
            {family.mailDomains.map((mail) => (
              <li className="record-row family-row" key={mail.domain}>
                <div className="family-row-head">
                  <a className="family-row-name" href={hrefFor('mail', mail.domain)}>
                    E-mail for {mail.domain}
                  </a>
                  <StatusBadge tone={mail.active ? 'positive' : 'warning'}>
                    {mail.active ? 'Receives mail' : 'Waiting for its mail records'}
                  </StatusBadge>
                </div>
              </li>
            ))}
          </ul>
        )}
      </Section>
      <Section title="DNS" description="Where the records of this domain are managed.">
        {family.zones.length === 0 ? (
          <DnsOffer domain={family.domain} />
        ) : (
          <ul className="record-list" aria-label={`DNS of ${family.domain}`}>
            {family.zones.map((zone) => (
              <li className="record-row family-row" key={`${zone.connectionId}/${zone.name}`}>
                <div className="family-row-head">
                  <a className="family-row-name" href={hrefFor('dns', zone.connectionId, zone.name)}>
                    DNS records of {zone.name}
                  </a>
                  <span className="muted">{zone.connectionName}</span>
                </div>
                {zone.uses && zone.uses.length > 0 ? (
                  <p className="muted">
                    Used by <UsedBy uses={zone.uses} variant="inline" />
                  </p>
                ) : null}
              </li>
            ))}
          </ul>
        )}
      </Section>
      {family.added.length > 0 ? <AddedSection family={family} allHref={allHref} /> : null}
    </>
  )
}

export function FamilyPage({ domain, data, allHref }: { domain: string; data: DomainData; allHref: string }) {
  const family = data.status === 'ready' ? findFamily(data.families, domain) : undefined
  usePageTitle(family?.domain ?? domain)
  if (data.status === 'loading') return <LoadingState label="Loading your domains…" />
  if (data.status === 'error') {
    return (
      <ErrorState
        title="Couldn't load your domains"
        message="Check your connection and try again."
        onRetry={data.retry}
      />
    )
  }
  if (!family) {
    return (
      <EmptyState
        title="Domain not found"
        description={`None of your sites, redirects or mail domains uses ${domain}, and it isn't managed here.`}
        action={<a href={allHref}>Show all domains</a>}
      />
    )
  }
  return <FamilyContent family={family} sources={data.sources} states={data.states} allHref={allHref} />
}
