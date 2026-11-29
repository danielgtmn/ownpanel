import './settings.css'

export {
  finishSetup,
  getPanelChecks,
  getSettings,
  updateSettings,
  type PanelChecks,
  type PanelSettings,
  type PreviewDnsCheck,
  type SettingsChange,
} from './api.ts'
export { AddressPicker, ADDRESSES_PURPOSE } from './AddressPicker.tsx'
export { CERTIFICATE_EMAIL_LABEL, CertificateEmailForm } from './CertificateEmailForm.tsx'
export { LockedField } from './LockedField.tsx'
export { DnsRecords, PanelAddressDetails, PanelDomainForm, PanelStatus } from './PanelAddress.tsx'
export {
  initialAddressSelection,
  LOCKED_NOTE,
  normalizeDomain,
  validateDomain,
  validateEmail,
  panelReady,
  panelUrl,
  sameAddresses,
} from './rules.ts'
export { startPolling, type PollerOptions } from './poller.ts'
export { settingsKey, settingsQuery } from './queries.ts'
export { panelChecksKey, panelChecksQuery } from './usePanelChecks.ts'
export { announceSaved, finishWizard, saveSettings, warnIfNotApplied, type SaveResult } from './save.ts'
export {
  appActivityText,
  appLimitsText,
  appStateLabel,
  appSummary,
  appUsageText,
  getAppAvailability,
  listApps,
  mainVersion,
  type AppAvailability,
  type AppOverview,
  type AppOverviewVersion,
} from './apps.ts'
export {
  activityText,
  buildSummary,
  formatDuration,
  formatSize,
  getBuildAvailability,
  limitsText,
  type BuildAvailability,
  type BuildSummary,
} from './builds.ts'
export { appAvailabilityQuery, buildAvailabilityQuery, installCommand, INSTALLER_URL } from './capabilities.ts'
export {
  getMailHealth,
  getMailReadiness,
  getMailService,
  healthLine,
  mailHealthKey,
  mailReadinessKey,
  mailServiceKey,
  pointMailHost,
  setUpMailHostSPF,
  validateMailHost,
  type HealthCheck,
  type HealthLine,
  type HealthState,
  type MailHealth,
} from './mailHealth.ts'
export { AppsStatus, BuildsStatus, ServerCommand } from './ServerStatus.tsx'
