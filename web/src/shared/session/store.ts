import { ApiError, errorMessage, request, setUnauthorizedHandler } from '../api/index.ts'
import type { SessionInfo, User } from './types.ts'

export type SessionState =
  | { status: 'loading' }
  | { status: 'unreachable'; message: string }
  | { status: 'setup' }
  | { status: 'signedOut'; notice: string | null }
  | { status: 'signedIn'; user: User; setupComplete: boolean }

export const SIGNED_OUT_NOTICE = 'You were signed out. Sign in again to continue where you left off.'

const listeners = new Set<() => void>()
let state: SessionState = { status: 'loading' }

function update(next: SessionState) {
  state = next
  listeners.forEach((listener) => listener())
}

export function getSessionState(): SessionState {
  return state
}

export function subscribeSession(listener: () => void) {
  listeners.add(listener)
  return () => {
    listeners.delete(listener)
  }
}

export function toSessionState(info: SessionInfo, notice: string | null = null): SessionState {
  if (info.user) return { status: 'signedIn', user: info.user, setupComplete: info.setup_complete !== false }
  if (info.setup_required) return { status: 'setup' }
  return { status: 'signedOut', notice }
}

function readSession(): Promise<SessionInfo> {
  return request<SessionInfo>('/session', { silentUnauthorized: true })
}

function signedOut(notice: string | null): SessionState {
  return { status: 'signedOut', notice }
}

export async function loadSession(notice: string | null = null): Promise<void> {
  try {
    const info = await readSession()
    update(toSessionState(info, notice))
  } catch (error) {
    if (state.status === 'loading' || state.status === 'unreachable') {
      update({ status: 'unreachable', message: errorMessage(error) })
    }
  }
}

// What signing in with a password led to: signed in, or a code is needed next (two-factor sign-in is on;
// the server keeps the waiting sign-in in a cookie the page can't read, so verifySignIn needs only the code).
export type SignInResult = 'signedIn' | 'codeNeeded'

export async function signIn(name: string, password: string): Promise<SignInResult> {
  const answer = await request<User | { code: string }>('/login', {
    method: 'POST',
    body: { name, password },
    silentUnauthorized: true,
  })
  if ('code' in answer && answer.code === 'two_factor_required') return 'codeNeeded'
  update({ status: 'signedIn', user: answer as User, setupComplete: await readSetupComplete() })
  return 'signedIn'
}

// Finishes a sign-in that needed a code: one from the authenticator app or a backup code.
export async function verifySignIn(code: string): Promise<void> {
  const user = await request<User>('/login/two-factor', { method: 'POST', body: { code }, silentUnauthorized: true })
  update({ status: 'signedIn', user, setupComplete: await readSetupComplete() })
}

export async function completeSetup(setupCode: string, name: string, password: string): Promise<void> {
  const user = await request<User>('/setup', {
    method: 'POST',
    body: { setup_code: setupCode, name, password },
    silentUnauthorized: true,
  })
  update({ status: 'signedIn', user, setupComplete: false })
}

async function readSetupComplete(): Promise<boolean> {
  try {
    const info = await readSession()
    return info.setup_complete !== false
  } catch {
    // Unknown: open the panel itself; an administrator can finish the setup under Settings.
    return true
  }
}

export function markSetupComplete() {
  if (state.status === 'signedIn' && !state.setupComplete) update({ ...state, setupComplete: true })
}

export async function signOutNow(): Promise<void> {
  await request<void>('/logout', { method: 'POST', silentUnauthorized: true, changesNoData: true })
  update(signedOut(null))
}

export async function signOutEverywhereNow(): Promise<void> {
  await request<void>('/account/logout-everywhere', { method: 'POST', silentUnauthorized: true, changesNoData: true })
  update(signedOut(null))
}

// Updates the signed-in person as shown, e.g. after turning two-factor sign-in on or off.
export function updateOwnUser(changes: Partial<User>) {
  if (state.status === 'signedIn') update({ ...state, user: { ...state.user, ...changes } })
}

export function endSession() {
  if (state.status !== 'signedIn') return
  update(signedOut(SIGNED_OUT_NOTICE))
}

export async function changePassword(current: string, next: string): Promise<void> {
  try {
    await request<void>('/account/password', {
      method: 'PUT',
      body: { current, new: next },
      silentUnauthorized: true,
    })
  } catch (error) {
    if (error instanceof ApiError && error.status === 401) {
      // A 401 here can mean a wrong current password or an ended login; ask which.
      try {
        const info = await readSession()
        if (!info.user) endSession()
      } catch {
        // Could not tell; the original message is shown.
      }
    }
    throw error
  }
}

// Sets or, with "", removes the signed-in person's own address. The server
// asks for the current password so an unattended login cannot change it.
export async function setOwnEmail(email: string, current: string): Promise<User> {
  const user = await request<User>('/account/email', { method: 'PUT', body: { email, current } })
  if (state.status === 'signedIn' && state.user.id === user.id) update({ ...state, user })
  return user
}

setUnauthorizedHandler(endSession)
