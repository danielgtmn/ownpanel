import { confirm } from '@ui-sdk/react/alert-dialog'
import { Button } from '@ui-sdk/react/button'
import { toast } from '@ui-sdk/react/toast'
import { useState } from 'react'
import { errorMessage, isNotFound } from '../../shared/api/index.ts'
import { usePageTitle } from '../../shared/hooks/index.ts'
import { useMutation, useQuery, useQueryClient, wentThrough } from '../../shared/query/index.ts'
import { hrefFor, navigate } from '../../shared/routing/index.ts'
import { ArrowLeftIcon, EmptyState, ErrorState, LoadingState, PageHeader, Section } from '../../shared/ui/index.ts'
import {
  dnsAvailableZonesKey,
  dnsConnectionsKey,
  listConnections,
  providerLabel,
  UsedBy,
  zonesNamed,
} from '../../shared/dns/index.ts'
import { adoptZone, deleteRecord, deleteZone, listAvailableZones, listRecords, listZones, releaseZone, saveRecord } from './api.ts'
import { DeleteDomainDialog } from './DeleteDomainDialog.tsx'
import { Nameservers } from './Nameservers.tsx'
import { RecordDialog, type RecordSubmit } from './RecordDialog.tsx'
import { TemplateDialog } from './TemplateDialog.tsx'
import {
  fullName,
  isEditableRecordSet,
  isProviderManaged,
  pendingChanges,
  setKey,
  sortRecordSets,
  ttlLabel,
  withChanges,
  type ConfirmedChanges,
} from './records.ts'
import { summarize } from './templates.ts'
import type { RecordBody, RecordSet, TemplateResult, Zone } from './types.ts'
import { deleteBlocked, findZone } from './zones.ts'

const backLink = (
  <a className="inline-link" href={hrefFor('dns')}>
    <ArrowLeftIcon />
    All domains
  </a>
)

function RecordName({ name, zone }: { name: string; zone: string }) {
  if (name === '@') return <span className="record-name">{zone}</span>
  return (
    <span className="record-name">
      {name}
      <span className="muted">.{zone}</span>
    </span>
  )
}

type RowProps = {
  set: RecordSet
  zone: string
  zoneReadOnly: boolean
  provider: string
  onEdit: (set: RecordSet) => void
  onDelete: (set: RecordSet) => Promise<void>
}

function RecordRow({ set, zone, zoneReadOnly, provider, onEdit, onDelete }: RowProps) {
  const editable = isEditableRecordSet(set, zoneReadOnly)
  const managed = isProviderManaged(set)
  const label = `${set.type} record for ${fullName(set.name, zone)}`
  return (
    <li className="record-row">
      <div className="record-main">
        <h3 className="record-title">
          <RecordName name={set.name} zone={zone} />
          <span className="record-type">{set.type}</span>
        </h3>
        <ul className="record-values" aria-label={`Values of the ${label}`}>
          {set.values.map((value, index) => (
            <li key={`${index}:${value}`}>{value}</li>
          ))}
        </ul>
        <p className="muted record-ttl">Cache time: {ttlLabel(set.ttl)}</p>
        {set.locked ? (
          <p className="notice">Locked. This record is protected and can't be changed here.</p>
        ) : null}
      </div>
      {editable ? (
        <div className="record-actions">
          <Button onClick={() => onEdit(set)}>
            Edit<span className="visually-hidden"> the {label}</span>
          </Button>
          <Button data-variant="destructive" pendingAnnouncement="Deleting" onClick={() => onDelete(set)}>
            Delete<span className="visually-hidden"> the {label}</span>
          </Button>
        </div>
      ) : managed ? (
        <p className="muted record-managed">Managed by {provider}</p>
      ) : null}
    </li>
  )
}

type LoadedProps = {
  connectionId: string
  zoneInfo: Zone
  records: RecordSet[]
}

function Loaded({ connectionId, zoneInfo, records }: LoadedProps) {
  const zone = zoneInfo.name
  const [dialog, setDialog] = useState<{ open: boolean; existing: RecordSet | null }>({ open: false, existing: null })
  const [deleting, setDeleting] = useState(false)
  const [templating, setTemplating] = useState(false)
  const [changes, setChanges] = useState<ConfirmedChanges>(new Map())
  const editable = !zoneInfo.read_only
  const queryClient = useQueryClient()
  const connections = useQuery({ queryKey: dnsConnectionsKey, queryFn: listConnections })
  const connection = connections.data?.find((c) => c.id === connectionId)
  // The provider's name where it is known; the account's own name otherwise.
  const provider = connection ? providerLabel(connection.provider) : zoneInfo.connection_name
  const blocked = deleteBlocked(zoneInfo, {
    name: zoneInfo.connection_name,
    provider,
    canWrite: connection?.can_write ?? null,
  })
  // Both leave the page as soon as the domain is gone here, before the refresh after the change would
  // load it again and find nothing.
  const stopManagingZone = useMutation({
    mutationFn: () => releaseZone(connectionId, zone),
    meta: { errorToast: true },
    onSuccess: () => navigate('dns'),
  })
  const deleteDomain = useMutation({
    mutationFn: (confirmName: string) => deleteZone(connectionId, zone, confirmName),
    onSuccess: () => navigate('dns'),
  })
  const saveRecordSet = useMutation({
    mutationFn: ({ name, type, body }: { name: string; type: string; body: RecordBody }) =>
      saveRecord(connectionId, zone, name, type, body),
  })
  const deleteRecordSet = useMutation({
    mutationFn: (set: RecordSet) => deleteRecord(connectionId, zone, set.name, set.type),
    meta: { errorToast: true },
  })
  usePageTitle(zone)

  // Once a reload brings a new list, forget the changes it shows by now.
  const [listed, setListed] = useState(records)
  if (listed !== records) {
    setListed(records)
    if (changes.size > 0) setChanges(pendingChanges(records, changes))
  }

  function confirmed(key: string, change: RecordSet | null) {
    setChanges((current) => new Map(current).set(key, change))
  }

  async function stopManaging() {
    const yes = await confirm({
      title: `Stop managing ${zone} here?`,
      description: `${zone} and its records stay at ${zoneInfo.connection_name} unchanged. You can add it here again at any time.`,
      confirmLabel: `Stop managing ${zone}`,
      cancelLabel: 'Cancel',
    })
    if (!yes) return
    if (await wentThrough(stopManagingZone.mutateAsync())) toast.success(`${zone} is no longer managed here.`)
  }

  async function removeDomain(confirmName: string) {
    await deleteDomain.mutateAsync(confirmName)
    setDeleting(false)
    toast.success(`${zone} was deleted.`)
  }

  const save: RecordSubmit = async (name, type, body) => {
    const saved = await saveRecordSet.mutateAsync({ name, type, body })
    confirmed(setKey(saved), saved)
    toast.success(`Saved the ${type} record for ${fullName(name, zone)}. DNS changes can take a few minutes to be visible.`)
    setDialog((current) => ({ ...current, open: false }))
  }

  async function templateApplied(title: string, result: TemplateResult) {
    const { writes } = summarize(result.changes)
    setTemplating(false)
    // The records come from the provider, which changes don't wait for: show the new ones first.
    await queryClient.refetchQueries({ queryKey: ['dns', 'zones', connectionId, zone] })
    toast.success(
      writes === 0
        ? `${title}: everything was already set up.`
        : `${title} is set up. DNS changes can take a few minutes to be visible.`,
    )
  }

  async function remove(set: RecordSet) {
    const target = fullName(set.name, zone)
    const yes = await confirm({
      title: `Delete the ${set.type} record for ${target}?`,
      description: `It's removed at ${provider} right away. This can't be undone.`,
      confirmLabel: 'Delete record',
      cancelLabel: 'Cancel',
    })
    if (!yes) return
    if (await wentThrough(deleteRecordSet.mutateAsync(set))) {
      confirmed(setKey(set), null)
      toast.success(`Deleted the ${set.type} record for ${target}.`)
    }
  }

  const sorted = sortRecordSets(withChanges(records, changes))

  return (
    <>
      <PageHeader
        back={backLink}
        title={zone}
        meta={<span className="muted">From {zoneInfo.connection_name}</span>}
        actions={
          editable ? (
            <>
              <Button onClick={() => setTemplating(true)}>Set up a service</Button>
              <Button data-variant="solid" onClick={() => setDialog({ open: true, existing: null })}>
                Add record
              </Button>
            </>
          ) : null
        }
      />
      {zoneInfo.read_only ? (
        <p className="notice notice-spaced">
          This domain is read only at {provider}, so its records can't be changed here.
        </p>
      ) : null}
      {zoneInfo.uses.length > 0 ? (
        <Section title="Used by" description={`What of yours has an address in ${zone}.`}>
          <UsedBy uses={zoneInfo.uses} label={`What uses ${zone}`} />
        </Section>
      ) : null}
      <Section title="Records" description="These records tell the internet where your domain's sites and services live.">
        {sorted.length === 0 ? (
          <EmptyState inSection title="No records yet" description="Add a record to get started." />
        ) : (
          <ul className="record-list" aria-label={`Records of ${zone}`}>
            {sorted.map((set) => (
              <RecordRow
                key={setKey(set)}
                set={set}
                zone={zone}
                zoneReadOnly={zoneInfo.read_only}
                provider={provider}
                onEdit={(existing) => setDialog({ open: true, existing })}
                onDelete={remove}
              />
            ))}
          </ul>
        )}
      </Section>
      <Section
        title="Nameservers"
        description={`Enter these where you registered ${zone}. The records here only work once the registrar uses them.`}
      >
        <Nameservers nameservers={zoneInfo.nameservers} domain={zone} />
      </Section>
      <Section
        title="Manage here"
        description={
          zoneInfo.uses.length > 0
            ? `${zone} stays here while something uses it (see Used by).`
            : `Takes ${zone} out of the panel. It stays at ${zoneInfo.connection_name} with all its records.`
        }
        actions={zoneInfo.uses.length > 0 ? null : <Button onClick={stopManaging}>Stop managing here</Button>}
      >
        {null}
      </Section>
      <Section
        title="Delete domain"
        description={`Removes the domain and all its records at ${provider}.`}
        tone="danger"
        actions={
          <Button
            data-variant="destructive"
            disabled={blocked !== null}
            aria-describedby={blocked ? 'zone-delete-blocked' : undefined}
            onClick={() => setDeleting(true)}
          >
            Delete domain
          </Button>
        }
      >
        {blocked ? (
          <p className="muted" id="zone-delete-blocked">
            {blocked}
          </p>
        ) : null}
      </Section>
      <DeleteDomainDialog
        open={deleting}
        onOpenChange={setDeleting}
        zone={zone}
        connectionName={zoneInfo.connection_name}
        onDelete={removeDomain}
      />
      {editable ? (
        <TemplateDialog
          open={templating}
          onOpenChange={setTemplating}
          connectionId={connectionId}
          zone={zone}
          onApplied={templateApplied}
        />
      ) : null}
      <RecordDialog
        open={dialog.open}
        onOpenChange={(open) => setDialog((current) => ({ ...current, open }))}
        zone={zone}
        existing={dialog.existing}
        onSubmit={save}
      />
    </>
  )
}

// A domain that isn't managed here: offered when one of the person's accounts has it.
function NotManaged({ connectionId, zone, onAdopted }: { connectionId: string | null; zone: string; onAdopted: () => Promise<void> }) {
  usePageTitle(zone)
  const manageHere = useMutation({
    mutationFn: (match: Zone) => adoptZone(match.connection_id, match.name),
    meta: { errorToast: true },
  })
  const available = useQuery({
    queryKey: dnsAvailableZonesKey,
    queryFn: listAvailableZones,
    enabled: connectionId !== null,
    select: (list) => zonesNamed(list.zones, zone).filter((z) => z.connection_id === connectionId),
    meta: { slow: true },
  })
  const match = available.status === 'success' ? available.data[0] : undefined
  if (available.isLoading) return <LoadingState label="Loading…" />
  if (match) {
    return (
      <EmptyState
        title={`${match.name} isn't managed here yet`}
        description={`It's in ${match.connection_name}. Manage it here to see and change its DNS records. Nothing changes at the provider.`}
        action={
          <Button
            data-variant="solid"
            pendingAnnouncement="Adding"
            onClick={async () => {
              if (await wentThrough(manageHere.mutateAsync(match))) {
                toast.success(`${match.name} is now managed here.`)
                await onAdopted()
              }
            }}
          >
            Manage DNS here
          </Button>
        }
      />
    )
  }
  return (
    <EmptyState
      title="Domain not found"
      description={`There's no domain "${zone}" in your connected accounts. The account may have been removed.`}
      action={<a href={hrefFor('dns')}>Back to all domains</a>}
    />
  )
}

export function ZonePage({ connectionId, zone }: { connectionId: string | null; zone: string }) {
  const data = useQuery({
    queryKey: ['dns', 'zones', connectionId, zone],
    queryFn: async () => {
      if (connectionId === null) return null
      const [zones, records] = await Promise.all([listZones(), listRecords(connectionId, zone)])
      const zoneInfo = findZone(zones, connectionId, zone)
      return zoneInfo ? { zoneInfo, records } : null
    },
    meta: { slow: true },
  })
  const reload = async () => {
    await data.refetch()
  }

  if (data.status === 'pending') return <LoadingState label="Loading records…" />
  if (data.status === 'error' && !isNotFound(data.error)) {
    return (
      <>
        {backLink}
        <ErrorState title="Couldn't load the records" message={errorMessage(data.error)} onRetry={() => data.refetch()} />
      </>
    )
  }
  if (data.status === 'error' || data.data === null || connectionId === null) {
    return <NotManaged connectionId={connectionId} zone={zone} onAdopted={reload} />
  }
  return <Loaded connectionId={connectionId} zoneInfo={data.data.zoneInfo} records={data.data.records} />
}
