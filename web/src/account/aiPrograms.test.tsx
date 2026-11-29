import { renderToStaticMarkup } from 'react-dom/server'
import { afterEach, describe, expect, it, vi } from 'vitest'
import { createTestQueryClient, withQuery } from '../shared/query/testing.tsx'
import { AIProgramsSection, ConnectedProgramsList } from './AIProgramsSection.tsx'
import {
  answerAndReturn,
  claudeCommand,
  connectRequestId,
  programName,
  programSettings,
  rightLocked,
  rightsText,
  toggleRight,
} from './aiPrograms.ts'
import {
  answerConnectRequest,
  loadConnectedPrograms,
  loadConnectRequest,
  removeConnectedProgram,
  type ConnectedProgram,
  type Me,
  type ProgramInfo,
} from './api.ts'
import { ConnectScreen, ConsentCard } from './ConnectScreen.tsx'
import { connectedProgramsKey, connectRequestKey } from './queries.ts'

const url = 'https://mail.example.com/mcp'
const noop = () => undefined

const me: Me = {
  address: 'anna@example.com',
  display_name: 'Anna Example',
  used_bytes: 0,
  messages: 0,
  quota_bytes: 0,
  app_passwords: [],
  app_passwords_only: false,
  free_busy_shown: true,
  notify_invitations: true,
  app_passwords_available: true,
  uses_known_days: 30,
  client: { server: 'mail.example.com', imap_port: 993, smtp_port: 465, smtp_starttls_port: 587, user_name_is_address: true },
  shared_with: [],
  access: [],
  ai_programs: { allowed: true, url },
}

const program: ProgramInfo = {
  name: 'Claude',
  self_reported: true,
  host: 'claude.ai',
  redirect_host: 'claude.ai',
}

const connected: ConnectedProgram[] = [
  {
    id: 'g1',
    name: 'Claude',
    self_reported: true,
    host: 'claude.ai',
    rights: ['read', 'organise', 'send-inside'],
    created_at: '2026-11-20T10:00:00Z',
    last_used_at: null,
  },
  {
    id: 'g2',
    name: 'Helper',
    self_reported: false,
    host: 'helper.example.org',
    rights: ['read'],
    created_at: '2026-11-21T10:00:00Z',
    last_used_at: '2026-11-22T10:00:00Z',
  },
]

function mockFetch(status: number, body: unknown) {
  const fn = vi.fn(async (_input: string, _init?: RequestInit) =>
    status === 204 ? new Response(null, { status }) : new Response(JSON.stringify(body), { status }),
  )
  vi.stubGlobal('fetch', fn)
  return fn
}

afterEach(() => {
  vi.unstubAllGlobals()
})

describe('AI programs set up by hand', () => {
  it('builds the settings with a placeholder, never a password', () => {
    expect(claudeCommand(url)).toBe(
      'claude mcp add --transport http mail https://mail.example.com/mcp --header "Authorization: Bearer <app password>"',
    )
    const settings = JSON.parse(programSettings(url))
    expect(settings.mcpServers.mail).toEqual({
      type: 'http',
      url,
      headers: { Authorization: 'Bearer <app password>' },
    })
  })

  it('shows the address, the examples and the connected programs when allowed', () => {
    const client = createTestQueryClient()
    client.setQueryData(connectedProgramsKey, connected)
    const html = renderToStaticMarkup(withQuery(<AIProgramsSection ai={{ allowed: true, url }} />, client))
    expect(html).toContain('Connected programs')
    expect(html).toContain(url)
    expect(html).toContain('claude mcp add')
    expect(html).toContain('Connected programs')
    expect(html).toContain('helper.example.org')
  })

  it('says it is turned off, without settings', () => {
    const html = renderToStaticMarkup(withQuery(<AIProgramsSection ai={{ allowed: false, url }} />))
    expect(html).toContain('turned this off')
    expect(html).not.toContain(url)
  })
})

describe('choosing what a program may do', () => {
  it('always keeps reading', () => {
    expect(toggleRight(['read'], 'read', false)).toEqual(['read'])
    expect(rightLocked(['read'], 'read')).toBe(true)
  })

  it('includes and locks sending within the organisation when sending to anyone', () => {
    const all = toggleRight(['read'], 'send-outside', true)
    expect(all).toEqual(['read', 'send-inside', 'send-outside'])
    expect(rightLocked(all, 'send-inside')).toBe(true)
    expect(toggleRight(all, 'send-inside', false)).toEqual(all)
    const back = toggleRight(all, 'send-outside', false)
    expect(back).toEqual(['read', 'send-inside'])
    expect(rightLocked(back, 'send-inside')).toBe(false)
    expect(toggleRight(back, 'organise', true)).toEqual(['read', 'organise', 'send-inside'])
  })

  it('describes the rights in words', () => {
    expect(rightsText(['read'])).toBe('May read')
    expect(rightsText(['read', 'organise', 'send-inside'])).toBe('May read, organise and send within your organisation')
    expect(rightsText(['read', 'send-inside', 'send-outside'])).toBe('May read and send to anyone')
  })

  it('marks names a program gave itself', () => {
    expect(programName(program)).toBe('Claude (name given by the program)')
    expect(programName({ ...program, self_reported: false })).toBe('Claude')
  })

  it('reads the request from the address', () => {
    expect(connectRequestId('?connect=abc123')).toBe('abc123')
    expect(connectRequestId('?other=1')).toBeNull()
    expect(connectRequestId('?connect=')).toBeNull()
  })
})

describe('connecting a program', () => {
  it('shows who asks above the sign-in when nobody is signed in', () => {
    const client = createTestQueryClient()
    client.setQueryData(connectRequestKey('r1'), { program, expires_at: '2026-11-29T12:00:00Z' })
    const html = renderToStaticMarkup(
      withQuery(
        <ConnectScreen
          host="mail.example.com"
          requestId="r1"
          me={null}
          notice={null}
          onSignedIn={noop}
          onSignedOut={noop}
          onLeave={noop}
        />,
        client,
      ),
    )
    expect(html).toContain('Connect Claude')
    expect(html).toContain('Claude (name given by the program)')
    expect(html).toContain('Returns to claude.ai')
    expect(html).toContain('E-mail address')
  })

  it('offers the choices with only reading chosen, and the signed-in mailbox', () => {
    const html = renderToStaticMarkup(
      withQuery(<ConsentCard host="mail.example.com" requestId="r1" program={program} me={me} onSignedOut={noop} />),
    )
    expect(html).toContain('anna@example.com')
    expect(html).toContain('Use another mailbox')
    for (const label of [
      'Read your mail',
      'Organise your mail',
      'Send mail within your organisation',
      'Send mail to anyone',
      'Allow',
      'Deny',
    ]) {
      expect(html).toContain(label)
    }
    expect(html.match(/aria-checked="true"/g)?.length).toBe(1)
  })

  it('locks sending within the organisation once sending to anyone is chosen', () => {
    const html = renderToStaticMarkup(
      withQuery(
        <ConsentCard
          host="mail.example.com"
          requestId="r1"
          program={program}
          me={me}
          onSignedOut={noop}
          initialRights={['read', 'send-inside', 'send-outside']}
        />,
      ),
    )
    expect(html.match(/aria-checked="true"/g)?.length).toBe(3)
  })

  it('says when the request has expired', async () => {
    const fetch = mockFetch(404, { error: 'This connection request has expired. Start connecting again from the program.' })
    await expect(loadConnectRequest('r1')).rejects.toThrow('has expired')
    expect(fetch.mock.calls[0][0]).toBe('/account/api/connect/r1')
  })

  it('sends the answer and goes back to the program', async () => {
    const fetch = mockFetch(200, { redirect_to: 'https://claude.ai/callback?code=x&state=y' })
    const go = vi.fn()
    await answerAndReturn(() => answerConnectRequest('r1', true, ['read', 'organise']), go)
    const [path, init] = fetch.mock.calls[0]
    expect(path).toBe('/account/api/connect/r1')
    expect(init?.method).toBe('POST')
    expect(new Headers(init?.headers).get('X-Ownpanel-Request')).toBe('1')
    expect(JSON.parse(String(init?.body))).toEqual({ accept: true, rights: ['read', 'organise'] })
    expect(go).toHaveBeenCalledWith('https://claude.ai/callback?code=x&state=y')
  })

  it('stays on the page when the answer fails', async () => {
    mockFetch(409, { error: 'Twenty programs are connected already.' })
    const go = vi.fn()
    await expect(answerAndReturn(() => answerConnectRequest('r1', true, ['read']), go)).rejects.toThrow('Twenty')
    expect(go).not.toHaveBeenCalled()
  })
})

describe('connected programs', () => {
  it('lists name, host, rights and use', () => {
    const html = renderToStaticMarkup(<ConnectedProgramsList programs={connected} onRemove={noop} />)
    expect(html).toContain('Claude (name given by the program)')
    expect(html).toContain('May read, organise and send within your organisation')
    expect(html).toContain('Not used yet')
    expect(html).toContain('Last used')
    expect(html).toContain('Remove')
  })

  it('says when none are connected', () => {
    expect(renderToStaticMarkup(<ConnectedProgramsList programs={[]} onRemove={noop} />)).toContain(
      'No programs connected yet',
    )
  })

  it('loads and removes them', async () => {
    let fetch = mockFetch(200, { programs: [{ ...connected[0], rights: null }] })
    const list = await loadConnectedPrograms()
    expect(fetch.mock.calls[0][0]).toBe('/account/api/connected-programs')
    expect(list[0].rights).toEqual([])
    fetch = mockFetch(204, null)
    await removeConnectedProgram('g/1')
    expect(fetch.mock.calls[0][0]).toBe('/account/api/connected-programs/g%2F1')
    expect(fetch.mock.calls[0][1]?.method).toBe('DELETE')
  })
})
