import { request } from '../../shared/api/index.ts'
import { formatSize, type BuildSummary } from './builds.ts'

// Whether this server can run apps (GET /api/apps/status, administrators only).
export type AppAvailability = {
  available: boolean
  // Why not: a fixed code. `detail` is the technical cause for administrators; it is not shown here.
  reason?: string
  detail?: string
  apps: number
  max_apps: number
  running: number
  failing: number
  unhealthy: number
  max_memory_bytes: number
  max_cpu_millis: number
  default_memory_bytes: number
  default_cpu_millis: number
  app_bytes: number
  disk_bytes: number
  free_bytes: number
}

export function getAppAvailability(signal?: AbortSignal): Promise<AppAvailability> {
  return request<AppAvailability>('/apps/status', { signal })
}

const REASONS: Record<string, string> = {
  off: 'Running apps was turned off for this server. To turn it on, run the installer again with the option --apps.',
  system:
    "This server's operating system can't keep apps apart from the rest of the server. Running apps needs Debian 12 or Ubuntu 24.04, or newer.",
  runtime: 'The part of the server that keeps apps apart is missing or too old. Run the installer again.',
  install: 'Setting up apps failed when the panel was installed or updated. Run the installer again and look at what it reports.',
  limits: "The limits on memory, processor time and processes of an app can't be enforced on this server.",
  disk: "The disk space set aside for apps isn't there or can't be used. The server may not have enough free space.",
  network:
    "Apps are stopped: the protection that keeps them away from this server's own services and network, and lets only visitors' requests reach them, isn't active. They start again on their own once it is back.",
  worker: "The service that runs apps isn't running.",
  not_configured: 'This panel was started without the service that runs apps.',
}

/** What the section says about running apps. */
export function appSummary(info: AppAvailability): BuildSummary {
  if (info.available) {
    return { tone: 'positive', title: 'This server can run apps', text: appLimitsText(info) }
  }
  if (info.reason === 'preparing') {
    return { tone: 'neutral', title: 'Getting ready to run apps', text: 'After an install or an update this takes a moment.' }
  }
  return {
    tone: 'warning',
    title: "This server can't run apps",
    text: REASONS[info.reason ?? ''] ?? 'The service that runs apps reports a problem. Run the installer again.',
  }
}

/** The limits of an app, in words. */
export function appLimitsText(info: AppAvailability): string {
  return [
    `Up to ${info.max_apps} ${info.max_apps === 1 ? 'app' : 'apps'}.`,
    `Each app runs apart from the panel, your other sites and the rest of the server, with up to ${formatSize(info.max_memory_bytes)} of memory and ${formatSize(info.app_bytes)} of disk space of its own.`,
  ].join(' ')
}

/** What runs right now, or '' when nothing does and nothing fails. */
export function appActivityText(info: AppAvailability): string {
  if (!info.available || (info.running === 0 && info.failing === 0)) return ''
  const parts = [`${info.running} running`]
  if (info.unhealthy > 0) parts.push(`${info.unhealthy} not answering properly`)
  if (info.failing > 0) parts.push(`${info.failing} not working`)
  return parts.join(', ')
}

// Every app on the server with what it uses (GET /api/apps, administrators only).
export type AppOverviewVersion = {
  version: string
  live: boolean
  state: string
  stopped: boolean
  restarts: number
  health?: string
  limits: { memory_bytes: number; cpu_millis: number; processes: number }
  usage?: { memory_bytes: number; cpu_millis: number; processes: number }
}

export type AppOverview = {
  site: string
  owner: string
  known: boolean
  versions: AppOverviewVersion[]
}

export function listApps(signal?: AbortSignal): Promise<AppOverview[]> {
  return request<AppOverview[]>('/apps', { signal })
}

type StateLabel = { tone: 'positive' | 'neutral' | 'warning'; label: string }

const STATES: Record<string, StateLabel> = {
  running: { tone: 'positive', label: 'Running' },
  starting: { tone: 'neutral', label: 'Starting' },
  restarting: { tone: 'warning', label: 'Crashed, starting again' },
  crash_loop: { tone: 'warning', label: 'Keeps crashing' },
  failed: { tone: 'warning', label: "Can't start" },
  stopped: { tone: 'neutral', label: 'Stopped' },
  paused: { tone: 'warning', label: 'Paused' },
}

/** A version's state in a word or two. */
export function appStateLabel(v: AppOverviewVersion): StateLabel {
  if (v.state === 'running' && v.health === 'unhealthy') return { tone: 'warning', label: 'Not answering properly' }
  return STATES[v.state] ?? { tone: 'neutral', label: 'Unknown' }
}

/** What a version uses against its limits, in words, or '' while it isn't measured. */
export function appUsageText(v: AppOverviewVersion): string {
  const u = v.usage
  if (!u) return ''
  const cpu = v.limits.cpu_millis > 0 ? Math.round((u.cpu_millis / v.limits.cpu_millis) * 100) : 0
  return [
    `${formatSize(u.memory_bytes)} of ${formatSize(v.limits.memory_bytes)} memory`,
    `${cpu}% of its processor time`,
    `${u.processes} of ${v.limits.processes} processes`,
  ].join(', ')
}

/** The version shown for an app: the live one, else the first. */
export function mainVersion(app: AppOverview): AppOverviewVersion | undefined {
  return app.versions.find((v) => v.live) ?? app.versions[0]
}
