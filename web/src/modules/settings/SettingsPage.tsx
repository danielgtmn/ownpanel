import { Button } from '@ui-sdk/react/button'
import { DialogClose } from '@ui-sdk/react/dialog'
import {
  NavigationMenu,
  NavigationMenuItem,
  NavigationMenuLink,
  NavigationMenuList,
} from '@ui-sdk/react/navigation-menu'
import { useEffect, useRef, useState, type ReactNode } from 'react'
import { errorMessage } from '../../shared/api/index.ts'
import { AREA } from '../../shared/areas/index.ts'
import { useMediaQuery, usePageTitle } from '../../shared/hooks/index.ts'
import {
  clearQuery,
  navigateTo,
  replaceHash,
  settingsHref,
  useSearchParams,
  type SettingsPageId,
} from '../../shared/routing/index.ts'
import type { ModuleProps } from '../types.ts'
import { pageForQuery, selectedSettingsPage, settingsPages } from './pages.ts'
import { useMutation, useQuery, useQueryClient } from '../../shared/query/index.ts'
import {
  AddressPicker,
  ADDRESSES_PURPOSE,
  announceSaved,
  CERTIFICATE_EMAIL_LABEL,
  CertificateEmailForm,
  initialAddressSelection,
  LOCKED_NOTE,
  PanelAddressDetails,
  PanelDomainForm,
  sameAddresses,
  saveSettings,
  settingsKey,
  settingsQuery,
  type PanelSettings,
} from '../../shared/settings/index.ts'
import { ErrorState, FormDialog, LoadingState, PageHeader, Section } from '../../shared/ui/index.ts'
import { useSession } from '../../shared/session/index.ts'
import { ConnectedAccountsSection } from './ConnectedAccountsSection.tsx'
import { GitHubSection } from './GitHubSection.tsx'
import { ipAccessNotice } from './rules.ts'
import { MailSection } from './MailSection.tsx'
import { PreviewsSection } from './PreviewsSection.tsx'
import { AppsSection } from './AppsSection.tsx'
import { BuildsSection } from './BuildsSection.tsx'
import { UpdatesSection } from './UpdatesSection.tsx'

type Saved = (next: PanelSettings) => void

function ChangeButton({ what, onClick }: { what: string; onClick: () => void }) {
  return (
    <Button onClick={onClick}>
      Change<span className="visually-hidden"> {what}</span>
    </Button>
  )
}

/** The current value of a setting: shown on the page, changed in a dialog. */
function Current({ label, locked, children }: { label: string; locked: boolean; children: ReactNode }) {
  return (
    <div className="setting-current">
      <span className="visually-hidden">{label}: </span>
      {children}
      {locked ? <p className="muted">{LOCKED_NOTE}, so it can't be changed here.</p> : null}
    </div>
  )
}

function AddressesForm({ settings, onSaved, onDone }: { settings: PanelSettings; onSaved: Saved; onDone: () => void }) {
  const [selected, setSelected] = useState(() => initialAddressSelection(settings))
  const [extra, setExtra] = useState<string[]>([])
  const [error, setError] = useState<string | undefined>()
  const saveAddresses = useMutation({ mutationFn: saveSettings })

  async function save() {
    if (selected.length === 0) {
      setError('Choose at least one address, or add one.')
      return
    }
    if (sameAddresses(selected, settings.server_ips)) {
      onDone()
      return
    }
    try {
      const result = await saveAddresses.mutateAsync({ server_ips: selected })
      onSaved(result.settings)
      announceSaved(result, 'Saved the server addresses.')
      onDone()
    } catch (caught) {
      setError(errorMessage(caught))
    }
  }

  return (
    <form className="form" onSubmit={(event) => event.preventDefault()} noValidate>
      <AddressPicker
        settings={settings}
        selected={selected}
        onSelectedChange={(next) => {
          setSelected(next)
          setError(undefined)
        }}
        extra={extra}
        onExtraChange={setExtra}
        error={error}
      />
      <div className="form-actions">
        <DialogClose>Cancel</DialogClose>
        <Button type="submit" data-variant="solid" pendingAnnouncement="Saving" onClick={save}>
          Save addresses
        </Button>
      </div>
    </form>
  )
}

function AddressesSection({ settings, onSaved }: { settings: PanelSettings; onSaved: Saved }) {
  const [open, setOpen] = useState(false)
  const locked = settings.server_ips_locked
  return (
    <Section
      title="Server addresses"
      description={`The IP addresses of this server. ${ADDRESSES_PURPOSE}`}
      actions={locked ? null : <ChangeButton what="the server addresses" onClick={() => setOpen(true)} />}
    >
      <Current label="Server addresses" locked={locked}>
        {settings.server_ips.length > 0 ? (
          <ul className="setting-values" aria-label="Server addresses">
            {settings.server_ips.map((ip) => (
              <li key={ip}>
                <code>{ip}</code>
              </li>
            ))}
          </ul>
        ) : (
          <p className="notice">No address chosen yet. Choose this server's public addresses so domains can point here.</p>
        )}
      </Current>
      <FormDialog
        open={open}
        onOpenChange={setOpen}
        title="Server addresses"
        description={`Choose the addresses that are reachable from the internet. ${ADDRESSES_PURPOSE}`}
      >
        <AddressesForm settings={settings} onSaved={onSaved} onDone={() => setOpen(false)} />
      </FormDialog>
    </Section>
  )
}

function PanelAddressSection({
  settings,
  onSaved,
  open,
  onOpenChange,
}: {
  settings: PanelSettings
  onSaved: Saved
  open: boolean
  onOpenChange: (open: boolean) => void
}) {
  const locked = settings.panel_domain_locked
  return (
    <Section
      title="Panel address"
      description="The domain the panel is opened at. With a domain, the panel gets a trusted certificate and browsers don't warn."
      actions={
        locked ? null : (
          <ChangeButton what="the panel address" onClick={() => onOpenChange(true)} />
        )
      }
    >
      <div className="settings-stack">
        <Current label="Panel domain" locked={locked}>
          {settings.panel_domain ? (
            <p className="setting-value">
              <code>{settings.panel_domain}</code>
            </p>
          ) : (
            <p className="muted">No domain. The panel is reached by this server's IP address.</p>
          )}
        </Current>
        <PanelAddressDetails settings={settings} />
      </div>
      <FormDialog
        open={open}
        onOpenChange={onOpenChange}
        title="Panel address"
        description="Choose the domain you'll open the panel at. Then point it to this server."
      >
        <PanelDomainForm
          settings={settings}
          onSaved={onSaved}
          askBeforeChange
          allowEmpty
          onDone={() => onOpenChange(false)}
        />
      </FormDialog>
    </Section>
  )
}

function CertificateSection({ settings, onSaved }: { settings: PanelSettings; onSaved: Saved }) {
  const [open, setOpen] = useState(false)
  const locked = settings.acme_email_locked
  return (
    <Section
      title="Certificate notices"
      description="The service that issues the certificates may write to this address about them, for example before one expires."
      actions={locked ? null : <ChangeButton what="the e-mail for certificate notices" onClick={() => setOpen(true)} />}
    >
      <Current label={CERTIFICATE_EMAIL_LABEL} locked={locked}>
        {settings.acme_email ? (
          <p className="setting-value">{settings.acme_email}</p>
        ) : (
          <p className="muted">No e-mail set. Certificates work without one.</p>
        )}
      </Current>
      <FormDialog
        open={open}
        onOpenChange={setOpen}
        title="Certificate notices"
        description="Where notices about the certificates of the panel and your sites go."
      >
        <CertificateEmailForm settings={settings} onSaved={onSaved} onDone={() => setOpen(false)} />
      </FormDialog>
    </Section>
  )
}

function useSetSettings(): Saved {
  const queryClient = useQueryClient()
  // A saved change answers with the new settings: show them at once (they also load again in the background).
  return (next) => queryClient.setQueryData(settingsKey, next)
}

function ServerPage({ settings }: { settings: PanelSettings }) {
  const setSettings = useSetSettings()
  const [panelOpen, setPanelOpen] = useState(false)
  // "Set panel domain" on another sub-page leads here with ?panel.
  const wantsPanel = useSearchParams().has('panel')
  const [seenPanel, setSeenPanel] = useState(false)
  if (wantsPanel !== seenPanel) {
    setSeenPanel(wantsPanel)
    if (wantsPanel && !settings.panel_domain_locked) setPanelOpen(true)
  }
  useEffect(() => {
    if (wantsPanel) clearQuery()
  }, [wantsPanel])
  const notice = ipAccessNotice(settings)

  return (
    <>
      {notice ? (
        <div className="notice settings-notice">
          <p>{notice}</p>
          {settings.panel_domain_locked ? null : (
            <Button onClick={() => setPanelOpen(true)}>Set panel domain</Button>
          )}
        </div>
      ) : null}
      <AddressesSection settings={settings} onSaved={setSettings} />
      <PanelAddressSection settings={settings} onSaved={setSettings} open={panelOpen} onOpenChange={setPanelOpen} />
      <CertificateSection settings={settings} onSaved={setSettings} />
    </>
  )
}

function ServicesPage() {
  const settings = useQuery(settingsQuery)
  const canSetPanelDomain = settings.data ? !settings.data.panel_domain_locked : false
  return (
    <>
      <ConnectedAccountsSection />
      <GitHubSection
        onSetPanelDomain={canSetPanelDomain ? () => navigateTo(settingsHref('server', { panel: '1' })) : undefined}
      />
    </>
  )
}

function MailPage({ settings }: { settings: PanelSettings }) {
  return <MailSection settings={settings} onSaved={useSetSettings()} />
}

function SitesPage({ settings }: { settings: PanelSettings }) {
  const setSettings = useSetSettings()
  return (
    <>
      <PreviewsSection settings={settings} onSaved={setSettings} />
      <BuildsSection />
      <AppsSection />
    </>
  )
}

// The parts that need the panel's settings wait for them; once loaded they stay even if loading again fails, so open dialogs keep what was typed.
function WithSettings({ children }: { children: (settings: PanelSettings) => ReactNode }) {
  const settings = useQuery(settingsQuery)
  if (settings.data) return children(settings.data)
  if (settings.isError) {
    return <ErrorState title="Couldn't load the settings" message={errorMessage(settings.error)} onRetry={() => settings.refetch()} />
  }
  return <LoadingState label="Loading settings…" />
}

function SubPage({ page }: { page: SettingsPageId }) {
  switch (page) {
    case 'server':
      return <WithSettings>{(settings) => <ServerPage settings={settings} />}</WithSettings>
    case 'services':
      return <ServicesPage />
    case 'mail':
      return <WithSettings>{(settings) => <MailPage settings={settings} />}</WithSettings>
    case 'sites':
      return <WithSettings>{(settings) => <SitesPage settings={settings} />}</WithSettings>
    case 'updates':
      return <UpdatesSection />
  }
}

function ServerSettings({ segments }: { segments: string[] }) {
  const query = useSearchParams()
  const requested = selectedSettingsPage(segments[0])
  const fromQuery = segments.length === 0 ? pageForQuery(query) : undefined
  const page = fromQuery ?? requested ?? 'server'
  const label = settingsPages.find((p) => p.id === page)?.label ?? AREA.settings
  usePageTitle(page === 'server' ? AREA.settings : `${label} · ${AREA.settings}`)
  const redirect = fromQuery !== undefined || requested === undefined || segments.length > 1
  useEffect(() => {
    if (redirect) replaceHash(settingsHref(page, Object.fromEntries(query)))
  }, [redirect, page, query])
  // On narrow screens the list is a row that scrolls sideways (arrow keys follow): keep the current page in view.
  const narrow = useMediaQuery('(max-width: 760px)')
  const nav = useRef<HTMLDivElement>(null)
  useEffect(() => {
    const row = nav.current
    const current = row?.querySelector<HTMLElement>('[aria-current="page"]')
    if (!row || !current || row.scrollWidth <= row.clientWidth) return
    row.scrollLeft = current.offsetLeft - (row.clientWidth - current.offsetWidth) / 2
  }, [page, narrow])

  return (
    <>
      <PageHeader title={AREA.settings} description="How this server is reached, and the services, mail and sites on it." />
      <div className="settings-layout">
        <NavigationMenu ref={nav} aria-label="Settings" orientation={narrow ? 'horizontal' : 'vertical'} className="settings-nav">
          <NavigationMenuList>
            {settingsPages.map((p) => (
              <NavigationMenuItem key={p.id}>
                <NavigationMenuLink href={settingsHref(p.id)} current={p.id === page}>
                  {p.label}
                </NavigationMenuLink>
              </NavigationMenuItem>
            ))}
          </NavigationMenuList>
        </NavigationMenu>
        <div className="settings-content">{redirect ? null : <SubPage key={page} page={page} />}</div>
      </div>
    </>
  )
}

function MemberSettings() {
  usePageTitle(AREA.settings)
  return (
    <>
      <PageHeader title={AREA.settings} description="The accounts this panel may use for you." />
      <ConnectedAccountsSection />
    </>
  )
}

export function SettingsPage({ segments }: ModuleProps) {
  const { user } = useSession()
  return user.role === 'admin' ? <ServerSettings segments={segments} /> : <MemberSettings />
}
