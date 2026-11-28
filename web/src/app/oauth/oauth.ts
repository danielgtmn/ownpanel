import { request } from '../../shared/api/index.ts'

// Programs (like assistants that use the panel's tools) connect on behalf of a signed-in person: the person
// signs in here, sees what the program asks for and agrees. The server sends the browser to these addresses.

export const CONSENT_PATH = '/oauth/consent'

// The only place the server sends people to sign in from: a program's request for access.
export const AUTHORIZE_PATH = '/api/auth/oauth2/authorize'

// Where to go after signing in, from ?return_to=: only back to a program's request for access on this site.
// The value is read the way the browser would read it (it drops tabs and line breaks, so "/\t/host" would
// lead to another site), and only that one address is accepted, so the link can't send a signed-in person
// anywhere else.
export function returnTo(search: string, origin: string = window.location.origin): string | null {
  const value = new URLSearchParams(search).get('return_to')
  if (!value || !value.startsWith('/')) return null
  let url: URL
  try {
    url = new URL(value, origin)
  } catch {
    return null
  }
  if (url.origin !== origin || url.pathname !== AUTHORIZE_PATH) return null
  return url.pathname + url.search
}

export type ConsentParams = { request: string } | { error: string } | null

export function consentParams(pathname: string, search: string): ConsentParams {
  if (pathname !== CONSENT_PATH) return null
  const params = new URLSearchParams(search)
  const error = params.get('error')
  if (error) return { error }
  return { request: params.get('request') ?? '' }
}

// Why a program can't connect, in fixed words: the text in the address could be written by anyone.
export function consentErrorText(error: string): string {
  switch (error) {
    case 'invalid_client':
      return "The program isn't known here, or its description couldn't be loaded."
    case 'invalid_request':
      return 'The program asked to come back to an address it never named.'
    default:
      return "The program sent a request that can't be answered."
  }
}

export type Program = {
  client_id: string
  client_name: string
  client_uri?: string
  logo_uri?: string
  redirect_uris: string[]
  // "metadata": the program describes itself at the address of its id; "dynamic": it registered itself;
  // otherwise the panel registered it.
  kind: string
}

export type AccessRequest = {
  client: Program
  scopes: { name: string; description: string }[]
  resource?: string
  redirect_uri: string
}

export type Connection = {
  client: Program
  scopes: string[]
  created_at: string
  updated_at: string
}

// The host of an address, or "" if it is none (for example a program's own scheme like app:/callback).
export function hostOf(address: string): string {
  try {
    const url = new URL(address)
    return url.host
  } catch {
    return ''
  }
}

// What the person can check about a program: its name is whatever the program says, its addresses are not.
export function programFacts(client: Program, redirectURI: string): { label: string; value: string }[] {
  const facts: { label: string; value: string }[] = []
  if (client.kind === 'metadata') {
    const host = hostOf(client.client_id)
    if (host) facts.push({ label: 'Program published by', value: host })
  }
  const back = hostOf(redirectURI)
  facts.push({ label: 'Returns to', value: back || redirectURI })
  return facts
}

export function readRequest(id: string): Promise<AccessRequest> {
  return request<AccessRequest>(`/auth/oauth2/request?id=${encodeURIComponent(id)}`)
}

export async function decide(id: string, accept: boolean): Promise<string> {
  const { redirect_to } = await request<{ redirect_to: string }>('/auth/oauth2/consent', {
    method: 'POST',
    body: { request: id, accept },
  })
  return redirect_to
}

export async function listConnections(): Promise<Connection[]> {
  const { consents } = await request<{ consents: Connection[] }>('/auth/oauth2/consents')
  return consents
}

export function disconnect(clientID: string): Promise<void> {
  return request<void>('/auth/oauth2/consents/revoke', { method: 'POST', body: { client_id: clientID } })
}
