import { renderToStaticMarkup } from 'react-dom/server'
import { describe, expect, it } from 'vitest'
import { withQuery } from '../../shared/query/testing.tsx'
import { AppDataBody } from './AppDataSection.tsx'
import { dataUsedText, deleteDataText, formatDataSize, parseLimitMB, type AppData } from './appData.ts'

const MB = 1 << 20
const data: AppData = {
  state: 'ready',
  used_bytes: 12 * MB,
  limit_bytes: 1024 * MB,
  files: 42,
  files_limit: 66536,
  path: '/data',
  can_set_limit: true,
  max_limit_bytes: 3072 * MB,
  min_limit_bytes: 16 * MB,
  can_restore: true,
}
const noop = async () => undefined

describe('stored data of apps', () => {
  it('writes sizes as limits are set', () => {
    expect(formatDataSize(0)).toBe('0 MB')
    expect(formatDataSize(1000)).toBe('less than 1 MB')
    expect(formatDataSize(12 * MB)).toBe('12 MB')
    expect(formatDataSize(1024 * MB)).toBe('1 GB')
    expect(formatDataSize(1536 * MB)).toBe('1.5 GB')
    expect(dataUsedText(data)).toBe('12 MB of 1 GB used')
  })

  it('checks a new limit as the server does', () => {
    expect(parseLimitMB('2048', data)).toEqual({ bytes: 2048 * MB })
    expect(parseLimitMB('8', data)).toEqual({ error: 'The app may keep at least 16 MB.' })
    expect(parseLimitMB('11', { ...data, min_limit_bytes: MB })).toEqual({
      error: "The app keeps 12 MB already; the limit can't be lower.",
    })
    expect(parseLimitMB('4000', data)).toEqual({ error: 'There is room for at most 3072 MB.' })
    expect(parseLimitMB('1.5', data)).toEqual({ error: 'Enter a whole number of MB.' })
    expect(parseLimitMB('', data)).toEqual({ error: 'Enter a whole number of MB.' })
  })

  it('says what deleting the site deletes', () => {
    expect(deleteDataText(data)).toContain('with all the data it keeps (12 MB, 42 files and folders)')
    expect(deleteDataText(null)).toBe('The app and all its versions and stored data are deleted.')
    expect(deleteDataText({ ...data, state: 'new', used_bytes: 0 })).toBe('The app and all its versions and stored data are deleted.')
  })

  it('shows use, limit and restore to whoever may', () => {
    const html = renderToStaticMarkup(withQuery(<AppDataBody site="acme" data={data} onSaved={() => undefined} onRestored={noop} />))
    expect(html).toContain('12 MB of 1 GB used')
    expect(html).toContain('aria-valuenow="1"')
    expect(html).toContain('Limit in MB')
    expect(html).toContain('Restore from a backup')
    expect(html).toContain('<code>/data</code>')
    const member = renderToStaticMarkup(
      withQuery(
        <AppDataBody site="acme" data={{ ...data, can_set_limit: false, can_restore: false }} onSaved={() => undefined} onRestored={noop} />,
      ),
    )
    expect(member).not.toContain('Limit in MB')
    expect(member).not.toContain('Restore from a backup')
    const fresh = renderToStaticMarkup(
      withQuery(<AppDataBody site="acme" data={{ ...data, state: 'none', used_bytes: 0 }} onSaved={() => undefined} onRestored={noop} />),
    )
    expect(fresh).toContain('Nothing stored yet')
  })
})
