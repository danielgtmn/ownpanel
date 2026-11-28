import { renderToStaticMarkup } from 'react-dom/server'
import { describe, expect, it } from 'vitest'
import {
  appStateText,
  atText,
  formatCpu,
  formatMemory,
  formatLogSize,
  keepNewest,
  lastProblemText,
  parseLogEvent,
  restartsText,
  sinceText,
  usageRows,
  usedPercent,
  type AppVersion,
} from './app.ts'
import { AppVersionState, OutputLines, UsageMeters } from './AppSection.tsx'

const now = Date.parse('2026-11-28T12:10:00Z')

const running: AppVersion = {
  version: '20261128T120000Z-abc123',
  live: true,
  state: 'running',
  since: '2026-11-28T12:05:00Z',
  stopped: false,
  restarts: 0,
  limits: {
    memory_bytes: 512 * 1024 ** 2,
    cpu_millis: 1000,
    processes: 512,
    log_bytes: 10 * 1024 ** 2,
  },
  usage: {
    memory_bytes: 128 * 1024 ** 2,
    cpu_millis: 250,
    processes: 12,
    at: '2026-11-28T12:09:55Z',
  },
}

describe('the state of an app', () => {
  it('says what it does in words', () => {
    expect(appStateText(running, now)).toEqual({
      tone: 'positive',
      label: 'Running',
      text: 'Running for 5 minutes.',
    })
    expect(appStateText({ ...running, health: 'unhealthy', health_message: 'it answered 500' }, now).label).toBe(
      'Not answering properly',
    )
    const crashed = appStateText({ ...running, state: 'restarting', retry_at: '2026-11-28T12:10:20Z' }, now)
    expect(crashed).toMatchObject({
      tone: 'warning',
      label: 'Crashed, starting again',
    })
    expect(crashed.text).toContain('in 20 seconds')
    expect(appStateText({ ...running, state: 'crash_loop' }, now).label).toBe('Keeps crashing')
    expect(appStateText({ ...running, state: 'failed' }, now).label).toBe("Can't start")
    expect(appStateText({ ...running, state: 'stopped', stopped: true }, now).text).toContain('Visitors get an error')
    expect(appStateText({ ...running, state: 'paused' }, now).label).toBe('Paused')
    expect(appStateText({ ...running, state: 'something-new' }, now).label).toBe('Unknown')
  })

  it('tells times relative to now', () => {
    expect(sinceText('2026-11-28T12:09:30Z', now)).toBe('for less than a minute')
    expect(sinceText('2026-11-28T11:09:00Z', now)).toBe('for 1 hour')
    expect(sinceText('2026-11-25T12:10:00Z', now)).toBe('for 3 days')
    expect(sinceText('garbage', now)).toBe('')
    expect(atText('2026-11-28T12:09:00Z', now)).toBe('now')
    expect(atText('2026-11-28T12:15:00Z', now)).toBe('in 5 minutes')
  })

  it('names the last problem and the restarts', () => {
    expect(lastProblemText({ ...running, out_of_memory: true })).toBe(
      'Last time it stopped because it needed more than its 512 MB of memory.',
    )
    expect(lastProblemText({ ...running, message: 'it ended with exit code 1' })).toBe(
      'Last problem: it ended with exit code 1.',
    )
    expect(lastProblemText(running)).toBe('')
    expect(restartsText({ ...running, restarts: 1 })).toBe('Started again once after it stopped by itself.')
    expect(restartsText({ ...running, restarts: 7 })).toBe('Started again 7 times after it stopped by itself.')
  })

  it('shows its use against its limits', () => {
    expect(usageRows(running).map((r) => r.value)).toEqual(['128 MB of 512 MB', '25% of 1 processor', '12 of 512'])
    expect(usageRows({ ...running, usage: undefined })).toEqual([])
    expect(formatMemory(1.5 * 1024 ** 3)).toBe('1.5 GB')
    expect(formatMemory(3.2 * 1024 ** 2)).toBe('3.2 MB')
    expect(formatCpu(500)).toBe('0.5 of a processor')
    expect(formatCpu(2000)).toBe('2 processors')
    expect(usedPercent(600, 512)).toBe(100)
    expect(usedPercent(1, 0)).toBe(0)
    const html = renderToStaticMarkup(<UsageMeters version={running} />)
    expect(html).toContain('role="meter"')
    expect(html).toContain('aria-valuenow="25"')
  })

  it('renders without technical words and with the version when it is not live', () => {
    const html = renderToStaticMarkup(<AppVersionState version={{ ...running, live: false, restarts: 2 }} now={now} />)
    expect(html).toContain('Running')
    expect(html).toContain('Version 20261128T120000Z-abc123')
    expect(html).toContain('Started again 2 times')
    expect(html).not.toMatch(/container|cgroup|podman|docker/i)
  })
})

describe('the output of an app', () => {
  it('reads only line events of the right form', () => {
    expect(parseLogEvent('{"time":"2026-11-28T12:00:00Z","text":"hi"}')).toEqual({
      time: '2026-11-28T12:00:00Z',
      text: 'hi',
    })
    expect(parseLogEvent('{"time":1,"text":"hi"}')).toBeNull()
    expect(parseLogEvent('not json')).toBeNull()
  })

  it('keeps only the newest lines', () => {
    const lines = Array.from({ length: 5 }, (_, i) => ({
      time: '',
      text: String(i),
    }))
    expect(keepNewest(lines, 3).map((l) => l.text)).toEqual(['2', '3', '4'])
    expect(keepNewest(lines, 10)).toBe(lines)
    // Also by size: long lines push out old ones before the line count does.
    const long = Array.from({ length: 5 }, (_, i) => ({ time: 't', text: String(i).repeat(100) }))
    expect(keepNewest(long, 10, 250).map((l) => l.text[0])).toEqual(['3', '4'])
  })

  it('says how much output is kept', () => {
    expect(formatLogSize(64 * 1024)).toBe('64 KB')
    expect(formatLogSize(10 * 1024 ** 2)).toBe('10 MB')
  })

  it('shows what the app printed as text, never as markup', () => {
    const html = renderToStaticMarkup(
      <OutputLines
        lines={[
          {
            time: '2026-11-28T12:00:00Z',
            text: '<img src=x onerror=alert(1)> & done',
          },
        ]}
      />,
    )
    expect(html).toContain('&lt;img src=x onerror=alert(1)&gt; &amp; done')
    expect(html).not.toContain('<img')
  })
})
