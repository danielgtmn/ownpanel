import { request } from '../../shared/api/index.ts'

// The app of a site: a program of the site that keeps running and answers
// visitors (GET /api/sites/{name}/app). Sites that don't run as an app
// answer 404; the site page then shows nothing of this.

export type AppLimits = {
  memory_bytes: number
  cpu_millis: number
  processes: number
  log_bytes: number
}

export type AppUsage = {
  memory_bytes: number
  cpu_millis: number
  processes: number
  at: string
}

export type AppVersion = {
  /** The name it runs under: the version, or the version started again after its settings changed. */
  version: string
  /** The version it runs. Older panels don't send it. */
  release?: string
  live: boolean
  state: string
  since?: string
  stopped: boolean
  started_at?: string
  retry_at?: string
  restarts: number
  exit_code?: number
  out_of_memory?: boolean
  message?: string
  health?: string
  health_since?: string
  health_message?: string
  long_unhealthy?: boolean
  limits: AppLimits
  usage?: AppUsage
}

export type SiteApp = {
  site: string
  versions: AppVersion[]
}

export type AppLogLine = { time: string; text: string }

const appPath = (site: string) => `/sites/${encodeURIComponent(site)}/app`

export function getSiteApp(site: string, signal?: AbortSignal): Promise<SiteApp> {
  return request<SiteApp>(appPath(site), { signal })
}

export function getAppLog(site: string, version: string): Promise<{ lines: AppLogLine[] }> {
  return request<{ lines: AppLogLine[] }>(`${appPath(site)}/log?version=${encodeURIComponent(version)}`)
}

export function restartApp(site: string, version: string): Promise<AppVersion> {
  return request<AppVersion>(`${appPath(site)}/restart`, {
    method: 'POST',
    body: { version },
  })
}

export function stopApp(site: string, version: string): Promise<AppVersion> {
  return request<AppVersion>(`${appPath(site)}/stop`, {
    method: 'POST',
    body: { version },
  })
}

/** The address of a version's live output (server-sent events). */
export function liveLogUrl(site: string, version: string): string {
  return `/api${appPath(site)}/log/live?version=${encodeURIComponent(version)}`
}

export type Tone = 'positive' | 'neutral' | 'warning'

/** A version's state in words: a short label and a longer explanation. */
export function appStateText(v: AppVersion, now = Date.now()): { tone: Tone; label: string; text: string } {
  const since = v.since ? ` ${sinceText(v.since, now)}` : ''
  switch (v.state) {
    case 'running':
      if (v.health === 'unhealthy') {
        return {
          tone: 'warning',
          label: 'Not answering properly',
          text: `It runs, but doesn't answer requests as it should${v.health_message ? `: ${v.health_message}` : ''}.`,
        }
      }
      return { tone: 'positive', label: 'Running', text: `Running${since}.` }
    case 'starting':
      return {
        tone: 'neutral',
        label: 'Starting',
        text: 'It is being started.',
      }
    case 'restarting':
      return {
        tone: 'warning',
        label: 'Crashed, starting again',
        text: `It stopped by itself${v.retry_at ? ` and starts again ${atText(v.retry_at, now)}` : ' and starts again shortly'}.`,
      }
    case 'crash_loop':
      return {
        tone: 'warning',
        label: 'Keeps crashing',
        text: `It stopped by itself again and again. It is still started again${v.retry_at ? ` (next ${atText(v.retry_at, now)})` : ''}, until you stop it or publish a fixed version.`,
      }
    case 'failed':
      return {
        tone: 'warning',
        label: "Can't start",
        text: 'It could not be started. It is tried again after a pause.',
      }
    case 'stopped':
      return {
        tone: 'neutral',
        label: 'Stopped',
        text: `Stopped${since}. Visitors get an error until you start it.`,
      }
    case 'paused':
      return {
        tone: 'warning',
        label: 'Paused',
        text: "The server stopped every app because the protection that keeps apps apart isn't active. It starts again on its own once it is back.",
      }
    default:
      return {
        tone: 'neutral',
        label: 'Unknown',
        text: 'The server reports a state the panel does not know.',
      }
  }
}

/** "for 5 minutes", "since 3 Nov 2026, 10:00". */
export function sinceText(since: string, now = Date.now()): string {
  const t = Date.parse(since)
  if (Number.isNaN(t)) return ''
  const seconds = Math.max(0, Math.round((now - t) / 1000))
  if (seconds < 60) return 'for less than a minute'
  const minutes = Math.round(seconds / 60)
  if (minutes < 60) return `for ${minutes} ${minutes === 1 ? 'minute' : 'minutes'}`
  const hours = Math.round(minutes / 60)
  if (hours < 48) return `for ${hours} ${hours === 1 ? 'hour' : 'hours'}`
  return `for ${Math.round(hours / 24)} days`
}

/** "in 20 seconds", "in 3 minutes", "now". */
export function atText(at: string, now = Date.now()): string {
  const t = Date.parse(at)
  if (Number.isNaN(t)) return 'shortly'
  const seconds = Math.round((t - now) / 1000)
  if (seconds <= 0) return 'now'
  if (seconds < 90) return `in ${seconds} ${seconds === 1 ? 'second' : 'seconds'}`
  return `in ${Math.round(seconds / 60)} minutes`
}

/** What went wrong last, in words, or ''. */
export function lastProblemText(v: AppVersion): string {
  if (v.out_of_memory)
    return `Last time it stopped because it needed more than its ${formatMemory(v.limits.memory_bytes)} of memory.`
  if (v.message) return `Last problem: ${v.message}.`
  return ''
}

export function restartsText(v: AppVersion): string {
  if (v.restarts <= 0) return ''
  return v.restarts === 1
    ? 'Started again once after it stopped by itself.'
    : `Started again ${v.restarts} times after it stopped by itself.`
}

export function formatMemory(bytes: number): string {
  const gib = bytes / 1024 ** 3
  if (gib >= 1) return `${gib.toLocaleString('en', { maximumFractionDigits: 1 })} GB`
  const mib = bytes / 1024 ** 2
  if (mib >= 10) return `${Math.round(mib).toLocaleString('en')} MB`
  return `${mib.toLocaleString('en', { maximumFractionDigits: 1 })} MB`
}

/** Processor time in thousandths of a CPU, as "0.25 of a processor" or "2 processors". */
export function formatCpu(millis: number): string {
  const n = millis / 1000
  if (n === 1) return '1 processor'
  if (n < 1) return `${n.toLocaleString('en', { maximumFractionDigits: 2 })} of a processor`
  return `${n.toLocaleString('en', { maximumFractionDigits: 2 })} processors`
}

export type UsageRow = {
  label: string
  value: string
  used: number
  limit: number
}

/** What a running version uses against its limits, or [] while it isn't measured. */
export function usageRows(v: AppVersion): UsageRow[] {
  const u = v.usage
  if (!u) return []
  const percentOf = (used: number, limit: number) => (limit > 0 ? Math.round((used / limit) * 100) : 0)
  return [
    {
      label: 'Memory',
      value: `${formatMemory(u.memory_bytes)} of ${formatMemory(v.limits.memory_bytes)}`,
      used: u.memory_bytes,
      limit: v.limits.memory_bytes,
    },
    {
      label: 'Processor',
      value: `${percentOf(u.cpu_millis, v.limits.cpu_millis)}% of ${formatCpu(v.limits.cpu_millis)}`,
      used: u.cpu_millis,
      limit: v.limits.cpu_millis,
    },
    {
      label: 'Processes',
      value: `${u.processes.toLocaleString('en')} of ${v.limits.processes.toLocaleString('en')}`,
      used: u.processes,
      limit: v.limits.processes,
    },
  ]
}

/** How much of a limit is used, 0 to 100. */
export function usedPercent(used: number, limit: number): number {
  if (limit <= 0) return 0
  return Math.min(100, Math.max(0, Math.round((used / limit) * 100)))
}

/** A line's time as the hour, minute and second it was printed. */
export function lineTime(time: string): string {
  const d = new Date(time)
  if (Number.isNaN(d.getTime())) return ''
  return d.toLocaleTimeString(undefined, {
    hour: '2-digit',
    minute: '2-digit',
    second: '2-digit',
    hour12: false,
  })
}

/** The newest lines of a log, at most max. */
export function keepNewest(lines: AppLogLine[], max: number, maxChars = Infinity): AppLogLine[] {
  let start = Math.max(0, lines.length - max)
  let chars = 0
  for (let i = lines.length - 1; i >= start; i--) {
    chars += lines[i].text.length + lines[i].time.length
    if (chars > maxChars) {
      start = i + 1
      break
    }
  }
  return start > 0 ? lines.slice(start) : lines
}

/** How much output is kept, as "64 KB" or "10 MB". */
export function formatLogSize(bytes: number): string {
  if (bytes < 1024 ** 2) return `${Math.max(1, Math.round(bytes / 1024))} KB`
  return formatMemory(bytes)
}

/** Parses a "line" event of the live output; null for anything else. */
export function parseLogEvent(data: string): AppLogLine | null {
  try {
    const v: unknown = JSON.parse(data)
    if (
      v &&
      typeof v === 'object' &&
      'time' in v &&
      'text' in v &&
      typeof v.time === 'string' &&
      typeof v.text === 'string'
    ) {
      return { time: v.time, text: v.text }
    }
  } catch {
    // not one
  }
  return null
}

/** The version a running copy belongs to, for people. */
export function versionLabel(v: Pick<AppVersion, 'version' | 'release'>): string {
  if (v.release && v.release !== v.version) return `Version ${v.release}, with its earlier settings`
  return `Version ${v.release || v.version}`
}
