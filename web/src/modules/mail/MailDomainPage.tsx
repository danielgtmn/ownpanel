import { confirm } from '@ui-sdk/react/alert-dialog'
import { Button } from '@ui-sdk/react/button'
import { DialogClose } from '@ui-sdk/react/dialog'
import { Field, FieldDescription, FieldLabel } from '@ui-sdk/react/field'
import { Input } from '@ui-sdk/react/input'
import { Meter, MeterIndicator, MeterTrack } from '@ui-sdk/react/meter'
import { toast } from '@ui-sdk/react/toast'
import { useId, useState, type FormEvent } from 'react'
import { errorMessage, isNotFound, isSavedButNotApplied } from '../../shared/api/index.ts'
import { formatDateTime } from '../../shared/format/index.ts'
import { usePageTitle } from '../../shared/hooks/index.ts'
import { useMutation, useQuery, useQueryClient, wentThrough } from '../../shared/query/index.ts'
import { hrefFor, mailSettingsHref, navigate } from '../../shared/routing/index.ts'
import { useSession } from '../../shared/session/index.ts'
import {
  ArrowLeftIcon,
  EmptyState,
  ErrorState,
  FormDialog,
  LoadingState,
  PageHeader,
  RowActions,
  scrollToSection,
  Section,
  StatusBadge,
  type MoreAction,
} from '../../shared/ui/index.ts'
import { AIAccessSection } from './AIAccessSection.tsx'
import { AliasDialog } from './AliasDialog.tsx'
import { BookingDialog } from './BookingDialog.tsx'
import { ClientSettingsList, ConnectDeviceDialog } from './ConnectDeviceDialog.tsx'
import {
  activateMailDomain,
  checkMailDomain,
  createAlias,
  createAppPassword,
  createMailbox,
  deleteAlias,
  deleteMailbox,
  deleteMailDomain,
  exportHref,
  getMailboxKinds,
  getMailDomain,
  getMailStatus,
  listAliases,
  listMailboxes,
  setMailboxKind,
  setMailboxLimits,
  setMailboxPassword,
  setResourceBooking,
  unblockMailbox,
  updateAlias,
  updateMailbox,
} from './api.ts'
import { ImportDialog } from './ImportDialog.tsx'
import { MailboxAppPasswords } from './MailboxAppPasswords.tsx'
import { mayUseAI } from './aiAccess.ts'
import { MailboxAISwitch } from './MailboxAISwitch.tsx'
import { MailboxBackupSwitch } from './MailboxBackupSwitch.tsx'
import {
  CreateAppPasswordDialog,
  CreateMailboxDialog,
  DisplayNameDialog,
  MailboxLimitsDialog,
  MailboxPasswordDialog,
  MakePersonalDialog,
  NewAppPasswordDialog,
} from './MailboxDialogs.tsx'
import { PersonalAccessPanel, SharedAccessPanel } from './MailboxSharing.tsx'
import { MailboxImports } from './MailboxImports.tsx'
import { MailboxRestore } from './MailboxRestore.tsx'
import { RestoreDialog } from './RestoreDialog.tsx'
import { MailboxRulesPanel } from './MailboxRulesPanel.tsx'
import { OrganisationSection } from './OrganisationSection.tsx'
import { mailKeys } from './queries.ts'
import { RecordsSection } from './RecordsSection.tsx'
import {
  accessFacts,
  aliasTitle,
  bookingFacts,
  domainState,
  sendLimitsText,
  showsBackupSwitch,
  senderPolicyText,
  sortAliases,
  usageShare,
  usageText,
} from './rules.ts'
import type {
  AliasOptions,
  BookingChange,
  LimitsChange,
  MailAlias,
  MailDomain,
  MailImport,
  Mailbox,
  MailboxChange,
  MailboxKind,
  MailStatus,
  NewMailbox,
} from './types.ts'

// A change that is saved but not yet passed on to the mail server is not a failure for the person.
async function saved(run: () => Promise<unknown>, success: string) {
  try {
    await run()
    toast.success(success)
  } catch (error) {
    if (!isSavedButNotApplied(error)) throw error
    toast.warning(errorMessage(error))
  }
}

// ---- status ----

// The records section's id, so the status can lead to it.
const RECORDS_ID = 'mail-records'

function StatusSection({ mail, isAdmin, serverNamed }: { mail: MailDomain; isAdmin: boolean; serverNamed: boolean }) {
  const state = domainState(mail)
  const activateDomain = useMutation({ mutationFn: activateMailDomain, meta: { errorToast: true } })
  const checkDomain = useMutation({ mutationFn: checkMailDomain, meta: { errorToast: true } })
  // A failure is shown by the change itself (meta.errorToast); the page shows the domain as the change left it.
  async function activate() {
    const next = await activateDomain.mutateAsync(mail.domain).catch(() => null)
    if (!next) return
    toast.success(`${mail.domain} now receives mail here.`)
  }
  async function check() {
    const next = await checkDomain.mutateAsync(mail.domain).catch(() => null)
    if (!next) return
    if (next.active) toast.success(`${mail.domain} now receives mail here.`)
    else toast.info('Not yet. The records are checked again every few minutes.')
  }
  if (mail.active) return null
  return (
    <Section
      title="Waiting for the mail records"
      actions={
        // Without a server name the records can't point here, so checking can't succeed.
        serverNamed ? (
          <>
            <Button onClick={() => scrollToSection(RECORDS_ID)}>Show the records</Button>
            <Button pendingAnnouncement="Checking" onClick={check}>
              Check now
            </Button>
          </>
        ) : null
      }
    >
      <div className="mail-waiting">
        <p>{state.sentence}</p>
        {mail.problem && serverNamed ? <p className="notice">{mail.problem}</p> : null}
        {mail.checked_at ? <p className="muted">Last checked {formatDateTime(mail.checked_at)}.</p> : null}
        {isAdmin ? (
          <p className="muted">
            Mail reaches this server another way, for example through a gateway?{' '}
            <Button pendingAnnouncement="Turning on" onClick={activate}>
              Receive mail here now
            </Button>
          </p>
        ) : null}
      </div>
    </Section>
  )
}

// ---- mailboxes ----

export function MailboxRow({
  mailbox,
  isAdmin,
  aiAllowed,
  onPassword,
  onConnect,
  onDisplayName,
  onLimits,
  onCreateAppPassword,
  onImport,
  onChooseFolders,
  onImportsSettled,
  onRestore,
  onRestoreSettled,
  onDownload,
  onUnblock,
  onDelete,
  onMakeShared,
  onMakePersonal,
  onMakeResource,
  onBooking,
  offerResource,
}: {
  mailbox: Mailbox
  isAdmin: boolean
  aiAllowed: boolean
  onPassword: (mailbox: Mailbox) => void
  onConnect: (mailbox: Mailbox) => void
  onDisplayName: (mailbox: Mailbox) => void
  onLimits: (mailbox: Mailbox) => void
  onCreateAppPassword: (mailbox: Mailbox) => void
  onImport: (mailbox: Mailbox) => void
  onChooseFolders: (mailbox: Mailbox, job: MailImport) => void
  onImportsSettled: () => void
  onRestore: (mailbox: Mailbox) => void
  onRestoreSettled: () => void
  onDownload: (mailbox: Mailbox) => Promise<void>
  onUnblock: (mailbox: Mailbox) => Promise<void>
  onDelete: (mailbox: Mailbox) => Promise<void>
  onMakeShared: (mailbox: Mailbox) => Promise<void>
  onMakePersonal: (mailbox: Mailbox) => void
  onMakeResource: (mailbox: Mailbox) => Promise<void>
  onBooking: (mailbox: Mailbox) => void
  // The mail server offers rooms and equipment.
  offerResource: boolean
}) {
  const share = usageShare(mailbox)
  const blocked = mailbox.usage?.blocked ?? false
  const resource = mailbox.kind === 'resource'
  // Nobody signs in to a shared mailbox or a room or equipment.
  const shared = mailbox.kind !== 'personal'
  const [appsOpen, setAppsOpen] = useState(false)
  const [accessOpen, setAccessOpen] = useState(false)
  const appsId = useId()
  const accessId = useId()
  const hasAccess = shared || mailbox.access_to.length > 0 || mailbox.shared_with.length > 0
  const [rulesOpen, setRulesOpen] = useState(false)
  const rulesId = useId()
  const away = mailbox.usage?.out_of_office ?? false
  const toggleAccess = () => setAccessOpen((open) => !open)
  const more: MoreAction[] = [
    { id: 'display-name', label: 'Display name', onSelect: () => onDisplayName(mailbox) },
    { id: 'limits', label: 'Limits', onSelect: () => onLimits(mailbox) },
    ...(hasAccess && !shared ? [{ id: 'sharing', label: accessOpen ? 'Hide sharing' : 'Sharing', onSelect: toggleAccess, opens: accessOpen ? undefined : accessId }] : []),
    ...(shared
      ? []
      : [{ id: 'apps', label: appsOpen ? 'Hide app passwords' : 'App passwords', onSelect: () => setAppsOpen((open) => !open), opens: appsOpen ? undefined : appsId }]),
    {
      id: 'rules',
      label: rulesOpen ? 'Hide out-of-office and forwarding' : 'Out-of-office and forwarding',
      onSelect: () => setRulesOpen((open) => !open),
      opens: rulesOpen ? undefined : rulesId,
    },
    { id: 'import', label: 'Import mail', onSelect: () => onImport(mailbox) },
    { id: 'restore', label: 'Restore from backup', onSelect: () => onRestore(mailbox) },
    { id: 'download', label: 'Download all mail', onSelect: () => onDownload(mailbox) },
    ...(shared ? [{ id: 'kind-personal', label: 'Make personal', onSelect: () => onMakePersonal(mailbox) }] : []),
    ...(mailbox.kind !== 'shared' ? [{ id: 'kind-shared', label: 'Make shared', onSelect: () => onMakeShared(mailbox) }] : []),
    ...(offerResource && !resource
      ? [{ id: 'kind-resource', label: 'Make a room or equipment', onSelect: () => onMakeResource(mailbox) }]
      : []),
    { id: 'delete', label: 'Delete mailbox', destructive: true, onSelect: () => onDelete(mailbox) },
  ]
  return (
    <li className="record-row">
      <div className="record-main mail-mailbox-main">
        <h3 className="record-title">
          {mailbox.address}
          {shared ? (
            <>
              {' '}
              <StatusBadge tone="neutral">
                {resource ? (mailbox.booking?.type === 'equipment' ? 'Equipment' : 'Room') : 'Shared'}
              </StatusBadge>
            </>
          ) : null}
          {blocked ? (
            <>
              {' '}
              <StatusBadge tone="warning">Can't send</StatusBadge>
            </>
          ) : null}
          {away ? (
            <>
              {' '}
              <StatusBadge tone="neutral">Out of office</StatusBadge>
            </>
          ) : null}
        </h3>
        {blocked ? (
          <p className="mail-blocked">
            {mailbox.usage?.blocked_reason || 'The mail server stopped this mailbox from sending.'}
            {isAdmin ? '' : ' An administrator can let it send again.'}
          </p>
        ) : null}
        <div className="mail-usage">
          {share !== null ? (
            <Meter value={Math.round(share * 100)} aria-label={`Storage used by ${mailbox.address}`}>
              <MeterTrack>
                <MeterIndicator />
              </MeterTrack>
            </Meter>
          ) : null}
          <span className="muted">{usageText(mailbox)}</span>
        </div>
        <ul className="record-facts">
          {mailbox.display_name ? <li>Display name: {mailbox.display_name}</li> : null}
          <li>{sendLimitsText(mailbox)}</li>
          {!shared && mailbox.app_passwords_only ? <li>Mail programs sign in with app passwords only</li> : null}
          {bookingFacts(mailbox).map((fact) => (
            <li key={fact}>{fact}</li>
          ))}
          {accessFacts(mailbox).map((fact) => (
            <li key={fact}>{fact}</li>
          ))}
          {isAdmin && mailbox.owner ? <li>Owner: {mailbox.owner}</li> : null}
        </ul>
        {showsBackupSwitch(mailbox) ? <MailboxBackupSwitch mailbox={mailbox} /> : null}
        <MailboxAISwitch mailbox={mailbox} domainAllowed={aiAllowed} />
      </div>
      <RowActions subject={mailbox.address} more={more}>
        {isAdmin && blocked ? (
          <Button pendingAnnouncement="Allowing" onClick={() => onUnblock(mailbox)}>
            Allow sending<span className="visually-hidden"> from {mailbox.address}</span>
          </Button>
        ) : null}
        {resource ? (
          <Button onClick={() => onBooking(mailbox)}>
            Booking rules<span className="visually-hidden"> of {mailbox.address}</span>
          </Button>
        ) : null}
        {shared ? (
          <Button aria-expanded={accessOpen} aria-controls={accessId} onClick={toggleAccess}>
            {accessOpen ? 'Hide people with access' : 'People with access'}
            <span className="visually-hidden"> of {mailbox.address}</span>
          </Button>
        ) : (
          <>
            <Button onClick={() => onPassword(mailbox)}>
              Set password<span className="visually-hidden"> of {mailbox.address}</span>
            </Button>
            <Button onClick={() => onConnect(mailbox)}>
              Connect a device<span className="visually-hidden"> to {mailbox.address}</span>
            </Button>
          </>
        )}
      </RowActions>
      {accessOpen && hasAccess ? (
        <div id={accessId} className="mail-apps-panel" tabIndex={-1}>
          <h4>{shared ? 'People with access' : 'Sharing'}</h4>
          {shared ? (
            <SharedAccessPanel mailbox={mailbox} />
          ) : (
            <PersonalAccessPanel mailbox={mailbox} />
          )}
        </div>
      ) : null}
      {appsOpen && !shared ? (
        <div id={appsId} className="mail-apps-panel" tabIndex={-1}>
          <h4>App passwords</h4>
          <MailboxAppPasswords mailbox={mailbox} onCreate={onCreateAppPassword} />
        </div>
      ) : null}
      {rulesOpen ? (
        <div id={rulesId} className="mail-apps-panel" tabIndex={-1}>
          <h4>Out-of-office and forwarding</h4>
          <MailboxRulesPanel mailbox={mailbox} />
        </div>
      ) : null}
      <MailboxImports
        target={mailbox}
        onChoose={(job) => onChooseFolders(mailbox, job)}
        onSettled={onImportsSettled}
      />
      <MailboxRestore target={mailbox} onSettled={onRestoreSettled} />
    </li>
  )
}

// startDownload saves a file the server sends, like a click on a link.
function startDownload(href: string) {
  const link = document.createElement('a')
  link.href = href
  link.download = ''
  document.body.append(link)
  link.click()
  link.remove()
}

function MailboxesSection({ domain, active, aiAllowed }: { domain: string; active: boolean; aiAllowed: boolean }) {
  const mailboxes = useQuery({ queryKey: mailKeys.mailboxes(domain), queryFn: () => listMailboxes(domain) })
  const queryClient = useQueryClient()
  const { isAdmin } = useSession()
  const [creating, setCreating] = useState(false)
  // created: the dialog is the next step after creating the mailbox.
  const [connect, setConnect] = useState<{ mailbox: Mailbox; created: boolean } | null>(null)
  const [passwordFor, setPasswordFor] = useState<Mailbox | null>(null)
  const [limitsFor, setLimitsFor] = useState<Mailbox | null>(null)
  const [nameFor, setNameFor] = useState<Mailbox | null>(null)
  const [personalFor, setPersonalFor] = useState<Mailbox | null>(null)
  const [bookingFor, setBookingFor] = useState<Mailbox | null>(null)
  // Rooms and equipment are offered once the mail server knows them.
  const kinds = useQuery({ queryKey: mailKeys.kinds, queryFn: getMailboxKinds })
  const offerResource = kinds.status === 'success' && kinds.data.includes('resource')
  const [appFor, setAppFor] = useState<Mailbox | null>(null)
  // The new app password, shown once; dropped when its dialog closes.
  const [newApp, setNewApp] = useState<{ address: string; name: string; password: string } | null>(null)
  const [importInto, setImportInto] = useState<{ mailbox: Mailbox; ready: MailImport | null } | null>(null)
  const [importOpen, setImportOpen] = useState(false)
  const [restoreFor, setRestoreFor] = useState<Mailbox | null>(null)
  const addMailbox = useMutation({ mutationFn: (mailbox: NewMailbox) => createMailbox(domain, mailbox) })
  // Making a mailbox personal and setting a password send the password: not kept after the answer.
  const changeKind = useMutation({
    mutationFn: ({ id, kind, password }: { id: string; kind: MailboxKind; password?: string }) =>
      setMailboxKind(id, kind, password),
    gcTime: 0,
  })
  // Making a mailbox shared comes from a confirmation, not a form, so its failure is a toast.
  const makeSharedMailbox = useMutation({
    mutationFn: (id: string) => setMailboxKind(id, 'shared'),
    meta: { errorToast: true },
  })
  const makeResourceMailbox = useMutation({
    mutationFn: (id: string) => setMailboxKind(id, 'resource'),
    meta: { errorToast: true },
  })
  const changeBooking = useMutation({
    mutationFn: ({ id, change }: { id: string; change: BookingChange }) => setResourceBooking(id, change),
  })
  const changeMailbox = useMutation({
    mutationFn: ({ id, change }: { id: string; change: MailboxChange }) => updateMailbox(id, change),
  })
  // The answer holds the new password: not kept once the dialog has it.
  const addAppPassword = useMutation({
    mutationFn: ({ id, name }: { id: string; name: string }) => createAppPassword(id, name),
    gcTime: 0,
  })
  const changePassword = useMutation({
    mutationFn: ({ id, password }: { id: string; password: string }) => setMailboxPassword(id, password),
    gcTime: 0,
  })
  const changeLimits = useMutation({
    mutationFn: ({ id, change }: { id: string; change: LimitsChange }) => setMailboxLimits(id, change),
  })
  const allowSending = useMutation({ mutationFn: unblockMailbox, meta: { errorToast: true } })
  const removeMailbox = useMutation({ mutationFn: deleteMailbox, meta: { errorToast: true } })

  function openImport(mailbox: Mailbox, ready: MailImport | null) {
    setImportInto({ mailbox, ready })
    setImportOpen(true)
  }

  // An upload that ended without a change of the panel's data (the file arrived, the dialog closed) is
  // shown in the mailbox's imports only after asking again.
  function refreshImports(mailbox: Mailbox) {
    void queryClient.invalidateQueries({ queryKey: mailKeys.imports(mailbox) })
  }

  async function download(mailbox: Mailbox) {
    const yes = await confirm({
      title: `Download all mail of ${mailbox.address}?`,
      description:
        'You get one .zip file with every folder of the mailbox. It can be imported here again or opened with mail programs that read .mbox files. The download is noted in the activity log.',
      confirmLabel: 'Download all mail',
      cancelLabel: 'Cancel',
    })
    if (yes) startDownload(exportHref(mailbox.domain, mailbox.local_part))
  }

  async function create(mailbox: NewMailbox) {
    const address = `${mailbox.local_part}@${domain}`
    const result: { created?: Mailbox } = {}
    await saved(
      async () => {
        result.created = await addMailbox.mutateAsync(mailbox)
      },
      mailbox.kind === 'shared'
        ? `${address} was created. Open “People with access” to choose who may use it.`
        : mailbox.kind === 'resource'
          ? `${address} was created. Open “Booking rules” to choose who may book it.`
          : `${address} was created.`,
    )
    setCreating(false)
    // The next step for a personal mailbox: a device to read it on.
    if (result.created && mailbox.kind === 'personal') setConnect({ mailbox: result.created, created: true })
  }

  async function makeShared(mailbox: Mailbox) {
    const yes = await confirm({
      title: `Make ${mailbox.address} a shared mailbox?`,
      description:
        mailbox.kind === 'resource'
          ? 'Its calendar no longer answers invitations by itself, and its booking rules are removed. The people with access keep it, and the bookings stay in its calendar.'
          : 'Nobody can sign in to it directly any more: its password and app passwords are removed, and every mail program and phone signed in to it is signed out at once. The mail stays. Afterwards, choose the people of the organisation who may use it with their own sign-in.',
      confirmLabel: 'Make shared',
      cancelLabel: 'Cancel',
    })
    if (!yes) return
    if (await wentThrough(makeSharedMailbox.mutateAsync(mailbox.id))) toast.success(`${mailbox.address} is now a shared mailbox.`)
  }

  async function makeResource(mailbox: Mailbox) {
    const yes = await confirm({
      title: `Make ${mailbox.address} a room or equipment?`,
      description:
        mailbox.kind === 'personal'
          ? 'Nobody can sign in to it directly any more: its password and app passwords are removed, and every mail program and phone signed in to it is signed out at once. Its calendar then answers invitations from the organisation by itself. Afterwards, set its booking rules and who looks after its bookings.'
          : 'Its calendar then answers invitations from the organisation by itself. The people with access keep it; those with write access look after the bookings.',
      confirmLabel: 'Make a room or equipment',
      cancelLabel: 'Cancel',
    })
    if (!yes) return
    if (await wentThrough(makeResourceMailbox.mutateAsync(mailbox.id)))
      toast.success(`${mailbox.address} is now a room or equipment. Open “Booking rules” to choose who may book it.`)
  }

  async function saveBooking(change: BookingChange) {
    if (!bookingFor) return
    const mailbox = bookingFor
    await saved(
      () => changeBooking.mutateAsync({ id: mailbox.id, change }),
      `The booking rules of ${mailbox.address} were saved.`,
    )
    setBookingFor(null)
  }

  async function makePersonal(password: string) {
    if (!personalFor) return
    const mailbox = personalFor
    await saved(
      () => changeKind.mutateAsync({ id: mailbox.id, kind: 'personal', password }),
      `${mailbox.address} is now a personal mailbox.`,
    )
    setPersonalFor(null)
  }

  async function setDisplayName(name: string) {
    if (!nameFor) return
    if (name !== nameFor.display_name) {
      await saved(
        () => changeMailbox.mutateAsync({ id: nameFor.id, change: { display_name: name } }),
        name ? `${nameFor.address} now sends as “${name}”.` : `${nameFor.address} no longer shows a display name.`,
      )
    }
    setNameFor(null)
  }

  async function createApp(name: string) {
    if (!appFor) return
    const mailbox = appFor
    // Errors stay in the form. The server always answers a saved app password with its password.
    const created = await addAppPassword.mutateAsync({ id: mailbox.id, name })
    setAppFor(null)
    setNewApp({ address: mailbox.address, name: created.name, password: created.password })
  }

  async function setPassword(password: string) {
    if (!passwordFor) return
    await saved(
      () => changePassword.mutateAsync({ id: passwordFor.id, password }),
      `The password of ${passwordFor.address} was changed.`,
    )
    setPasswordFor(null)
  }

  async function setLimits(change: LimitsChange) {
    if (!limitsFor) return
    if (Object.keys(change).length > 0) {
      await saved(
        () => changeLimits.mutateAsync({ id: limitsFor.id, change }),
        `The limits of ${limitsFor.address} were changed.`,
      )
    }
    setLimitsFor(null)
  }

  async function unblock(mailbox: Mailbox) {
    if (await wentThrough(allowSending.mutateAsync(mailbox.id))) toast.success(`${mailbox.address} can send again.`)
  }

  async function remove(mailbox: Mailbox) {
    const yes = await confirm({
      title: `Delete ${mailbox.address}?`,
      description: "All mail stored in this mailbox is deleted, and mail to the address is turned away. This can't be undone.",
      confirmLabel: 'Delete mailbox',
      cancelLabel: 'Cancel',
    })
    if (!yes) return
    if (await wentThrough(removeMailbox.mutateAsync(mailbox.id))) toast.success(`${mailbox.address} was deleted.`)
  }

  const addButton = (
    // While the domain waits for its records, setting them up is the page's primary action.
    <Button data-variant={active ? 'solid' : undefined} onClick={() => setCreating(true)}>
      Add mailbox
    </Button>
  )
  const list = mailboxes.status === 'success' ? mailboxes.data : []

  return (
    <Section title="Mailboxes" description="Each mailbox keeps the mail of one address." actions={list.length > 0 ? addButton : null}>
      {mailboxes.status === 'pending' ? <LoadingState label="Loading mailboxes…" /> : null}
      {mailboxes.status === 'error' ? (
        <ErrorState title="Couldn't load the mailboxes" message={errorMessage(mailboxes.error)} onRetry={() => mailboxes.refetch()} />
      ) : null}
      {mailboxes.status === 'success' && list.length === 0 ? (
        <EmptyState inSection title="No mailboxes yet" description={`Create one, like info@${domain}.`} action={addButton} />
      ) : null}
      {list.length > 0 ? (
        <ul className="record-list" aria-label={`Mailboxes on ${domain}`}>
          {list.map((mailbox) => (
            <MailboxRow
              key={mailbox.id}
              mailbox={mailbox}
              isAdmin={isAdmin}
              aiAllowed={aiAllowed}
              onPassword={setPasswordFor}
              onConnect={(box) => setConnect({ mailbox: box, created: false })}
              onDisplayName={setNameFor}
              onLimits={setLimitsFor}
              onCreateAppPassword={setAppFor}
              onImport={(box) => openImport(box, null)}
              onChooseFolders={openImport}
              onImportsSettled={() => void mailboxes.refetch()}
              onRestore={setRestoreFor}
              onRestoreSettled={() => {
                refreshImports(mailbox)
                void mailboxes.refetch()
              }}
              onDownload={download}
              onUnblock={unblock}
              onDelete={remove}
              onMakeShared={makeShared}
              onMakePersonal={setPersonalFor}
              onMakeResource={makeResource}
              onBooking={setBookingFor}
              offerResource={offerResource}
            />
          ))}
        </ul>
      ) : null}
      <CreateMailboxDialog
        open={creating}
        onOpenChange={setCreating}
        domain={domain}
        offerResource={offerResource}
        onSubmit={create}
      />
      <BookingDialog mailbox={bookingFor} onClose={() => setBookingFor(null)} onSubmit={saveBooking} />
      <ConnectDeviceDialog
        mailbox={connect?.mailbox ?? null}
        created={connect?.created}
        active={active}
        onClose={() => setConnect(null)}
      />
      <MakePersonalDialog mailbox={personalFor} onClose={() => setPersonalFor(null)} onSubmit={makePersonal} />
      <MailboxPasswordDialog mailbox={passwordFor} onClose={() => setPasswordFor(null)} onSubmit={setPassword} />
      <MailboxLimitsDialog mailbox={limitsFor} isAdmin={isAdmin} onClose={() => setLimitsFor(null)} onSubmit={setLimits} />
      <DisplayNameDialog mailbox={nameFor} onClose={() => setNameFor(null)} onSubmit={setDisplayName} />
      <CreateAppPasswordDialog mailbox={appFor} onClose={() => setAppFor(null)} onSubmit={createApp} />
      <NewAppPasswordDialog created={newApp} onClose={() => setNewApp(null)} />
      <RestoreDialog
        target={restoreFor}
        onClose={() => setRestoreFor(null)}
        onStarted={() => {
          const address = restoreFor?.address
          setRestoreFor(null)
          toast.success(`Restoring mail of ${address} has started. It goes on if you leave this page.`)
        }}
      />
      <ImportDialog
        key={importInto ? `${importInto.mailbox.id}:${importInto.ready?.id ?? 'new'}` : 'none'}
        target={importInto?.mailbox ?? null}
        ready={importInto?.ready ?? null}
        open={importOpen}
        onOpenChange={(open) => {
          setImportOpen(open)
          if (!open && importInto) refreshImports(importInto.mailbox)
        }}
      />
    </Section>
  )
}

// ---- forwarding ----

type AliasChange = { existing: MailAlias | null; localPart: string; targets: string[]; options: AliasOptions }

function AliasesSection({ domain }: { domain: string }) {
  const aliases = useQuery({ queryKey: mailKeys.aliases(domain), queryFn: () => listAliases(domain) })
  const [dialog, setDialog] = useState<{ open: boolean; existing: MailAlias | null }>({ open: false, existing: null })
  const saveAlias = useMutation({
    mutationFn: ({ existing, localPart, targets, options }: AliasChange) =>
      existing
        ? updateAlias(existing.id, localPart, targets, options)
        : createAlias(domain, localPart, targets, options),
  })
  const removeAlias = useMutation({ mutationFn: deleteAlias, meta: { errorToast: true } })

  async function save(localPart: string, targets: string[], options: AliasOptions) {
    const existing = dialog.existing
    const label = localPart === '*' ? `Mail to all other addresses on ${domain}` : `Mail to ${localPart}@${domain}`
    await saved(
      () => saveAlias.mutateAsync({ existing, localPart, targets, options }),
      `${label} now goes to ${targets.join(', ')}.`,
    )
    setDialog((current) => ({ ...current, open: false }))
  }

  async function remove(alias: MailAlias) {
    const yes = await confirm({
      title: `Delete the forwarding of ${aliasTitle(alias)}?`,
      description: 'Mail to this address is no longer passed on and is turned away, unless a mailbox has the address.',
      confirmLabel: 'Delete forwarding',
      cancelLabel: 'Cancel',
    })
    if (!yes) return
    if (await wentThrough(removeAlias.mutateAsync(alias.id))) toast.success('The forwarding was deleted.')
  }

  const addButton = <Button onClick={() => setDialog({ open: true, existing: null })}>Add forwarding</Button>
  const list = aliases.status === 'success' ? sortAliases(aliases.data) : []

  return (
    <Section
      title="Forwarding"
      description="Addresses without a mailbox that pass mail on to other addresses."
      actions={list.length > 0 ? addButton : null}
    >
      {aliases.status === 'pending' ? <LoadingState label="Loading forwarding…" /> : null}
      {aliases.status === 'error' ? (
        <ErrorState title="Couldn't load the forwarding" message={errorMessage(aliases.error)} onRetry={() => aliases.refetch()} />
      ) : null}
      {aliases.status === 'success' && list.length === 0 ? (
        <EmptyState
          inSection
          title="No forwarding yet"
          description={`Pass mail to sales@${domain} or to every unknown address on to a mailbox.`}
          action={addButton}
        />
      ) : null}
      {list.length > 0 ? (
        <ul className="record-list" aria-label={`Forwarding on ${domain}`}>
          {list.map((alias) => (
            <li className="record-row" key={alias.id}>
              <div className="record-main">
                <h3 className="record-title">{aliasTitle(alias)}</h3>
                <p className="muted mail-targets">Goes to {alias.targets.join(', ')}</p>
                {senderPolicyText(alias.sender_policy) || alias.hide_from_directory ? (
                  <ul className="record-facts">
                    {senderPolicyText(alias.sender_policy) ? <li>{senderPolicyText(alias.sender_policy)}</li> : null}
                    {alias.hide_from_directory ? <li>Hidden from the address book</li> : null}
                  </ul>
                ) : null}
              </div>
              <div className="record-actions">
                <Button onClick={() => setDialog({ open: true, existing: alias })}>
                  Edit<span className="visually-hidden"> {aliasTitle(alias)}</span>
                </Button>
                <Button data-variant="destructive" pendingAnnouncement="Deleting" onClick={() => remove(alias)}>
                  Delete<span className="visually-hidden"> {aliasTitle(alias)}</span>
                </Button>
              </div>
            </li>
          ))}
        </ul>
      ) : null}
      <AliasDialog
        open={dialog.open}
        onOpenChange={(open) => setDialog((current) => ({ ...current, open }))}
        domain={domain}
        existing={dialog.existing}
        catchAllTaken={list.some((alias) => alias.catch_all)}
        onSubmit={save}
      />
    </Section>
  )
}

// ---- settings for mail programs ----

function ClientSection({ data }: { data: MailStatus }) {
  if (!data.client.server) return null
  return (
    <Section
      title="Settings for mail programs"
      description="Enter these in a mail program or on a phone to read and send mail of a mailbox."
    >
      <ClientSettingsList client={data.client} />
      <p className="muted mail-client-auto">
        Most mail programs fill these in by themselves from the address. For a step by step setup, choose Connect a
        device on a mailbox.
      </p>
      {data.problem ? <p className="notice mail-client-problem">{data.problem}</p> : null}
    </Section>
  )
}

// ---- delete ----

function DeleteForm({ domain, onDelete }: { domain: string; onDelete: (confirm: string) => Promise<void> }) {
  const [typed, setTyped] = useState('')
  const [error, setError] = useState<string | null>(null)
  const [busy, setBusy] = useState(false)
  const matches = typed.trim().toLowerCase() === domain

  async function submit(event: FormEvent<HTMLFormElement>) {
    event.preventDefault()
    if (!matches) return
    setBusy(true)
    setError(null)
    try {
      await onDelete(typed.trim().toLowerCase())
    } catch (failure) {
      setError(errorMessage(failure))
      setBusy(false)
    }
  }

  return (
    <form className="form" onSubmit={submit} noValidate>
      <Field name="confirm">
        <FieldLabel>Type {domain} to confirm</FieldLabel>
        <Input
          value={typed}
          autoComplete="off"
          autoCapitalize="none"
          spellCheck={false}
          autoFocus
          onValueChange={(value) => {
            setTyped(value)
            setError(null)
          }}
        />
        <FieldDescription>The Delete button works once the name matches.</FieldDescription>
      </Field>
      {error ? (
        <p className="form-error" role="alert">
          {error}
        </p>
      ) : null}
      <div className="form-actions">
        <DialogClose disabled={busy}>Cancel</DialogClose>
        <Button type="submit" data-variant="destructive" disabled={!matches || busy}>
          {busy ? 'Deleting…' : 'Delete e-mail'}
        </Button>
      </div>
    </form>
  )
}

function DangerSection({ mail }: { mail: MailDomain }) {
  const [open, setOpen] = useState(false)
  // Leaves the page as soon as e-mail is gone here, before the refresh after the change would load the
  // domain again and find nothing. Saved but not applied yet: it is gone anyway.
  const leave = () => {
    setOpen(false)
    navigate('mail')
  }
  const deleteDomain = useMutation({
    mutationFn: ({ domain, confirm }: { domain: string; confirm: string }) => deleteMailDomain(domain, confirm),
    onSuccess: leave,
    onError: (error) => {
      if (isSavedButNotApplied(error)) leave()
    },
  })

  async function remove(typed: string) {
    try {
      await deleteDomain.mutateAsync({ domain: mail.domain, confirm: typed })
      toast.success(`E-mail for ${mail.domain} was deleted.`)
    } catch (error) {
      if (!isSavedButNotApplied(error)) throw error
      toast.warning(errorMessage(error))
    }
  }

  return (
    <Section
      title="Delete e-mail for this domain"
      tone="danger"
      description="Deletes every mailbox with all its stored mail and every forwarding of the domain."
      actions={
        <Button data-variant="destructive" onClick={() => setOpen(true)}>
          Delete e-mail
        </Button>
      }
    >
      <FormDialog
        open={open}
        onOpenChange={setOpen}
        title={`Delete e-mail for ${mail.domain}?`}
        description={`Every mailbox of ${mail.domain} (now ${mail.mailboxes}) with all its stored mail, and every forwarding, is deleted. Mail to its addresses is turned away. This can't be undone.`}
      >
        <DeleteForm domain={mail.domain} onDelete={remove} />
      </FormDialog>
    </Section>
  )
}

// ---- page ----

export function MailDomainPage({ domain }: { domain: string }) {
  const { isAdmin } = useSession()
  const resource = useQuery({ queryKey: mailKeys.domain(domain), queryFn: () => getMailDomain(domain) })
  // The mail service's own state: changes don't wait for it.
  const status = useQuery({ queryKey: mailKeys.status, queryFn: getMailStatus, meta: { slow: true } })
  usePageTitle(`E-mail of ${domain}`)

  const back = (
    <a className="inline-link" href={hrefFor('mail')}>
      <ArrowLeftIcon />
      All e-mail
    </a>
  )

  if (resource.status === 'pending') return <LoadingState label="Loading e-mail…" />
  if (resource.status === 'error') {
    if (isNotFound(resource.error)) {
      return (
        <EmptyState
          title="E-mail is not turned on here"
          description={`E-mail is not turned on for ${domain}, or you can't see it.`}
          action={<a href={hrefFor('mail')}>Show all e-mail</a>}
        />
      )
    }
    return <ErrorState title="Couldn't load the e-mail" message={errorMessage(resource.error)} onRetry={() => resource.refetch()} />
  }

  const mail = resource.data
  // Until the status is known, assume the server has a name rather than flashing a warning.
  const serverNamed = status.status !== 'success' || Boolean(status.data.client.server)
  const state = domainState(mail)
  const records = serverNamed ? <RecordsSection id={RECORDS_ID} domain={mail.domain} /> : null

  return (
    <>
      <PageHeader
        back={back}
        title={mail.domain}
        description="E-mail: mailboxes and forwarding for addresses on this domain."
        meta={<StatusBadge tone={state.tone}>{state.label}</StatusBadge>}
      />
      {serverNamed ? null : (
        <div className="notice mail-unnamed" role="status">
          <p>
            E-mail can't work yet: the mail server has no name.{' '}
            {isAdmin ? null : 'An administrator sets it in the settings.'}
          </p>
          {isAdmin ? <a href={mailSettingsHref({ name: true })}>Name the mail server</a> : null}
        </div>
      )}
      <StatusSection mail={mail} isAdmin={isAdmin} serverNamed={serverNamed} />
      {/* While waiting, the records are the next step; once mail arrives, they are only for reference. */}
      {!mail.active && records}
      <MailboxesSection domain={mail.domain} active={mail.active} aiAllowed={mayUseAI(mail)} />
      {mail.active && status.status === 'success' ? <ClientSection data={status.data} /> : null}
      <AliasesSection domain={mail.domain} />
      <AIAccessSection mail={mail} />
      <OrganisationSection mail={mail} />
      {mail.active && records}
      <DangerSection mail={mail} />
    </>
  )
}
