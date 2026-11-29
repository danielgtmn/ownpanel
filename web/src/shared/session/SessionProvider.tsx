import { confirm } from '@ui-sdk/react/alert-dialog'
import { useCallback, useMemo, type ReactNode } from 'react'
import { useMutation, wentThrough } from '../query/index.ts'
import { SessionContext, type Session } from './context.ts'
import { loadSession, signOutEverywhereNow, signOutNow } from './store.ts'
import type { User } from './types.ts'

export function SessionProvider({ user, children }: { user: User; children: ReactNode }) {
  // mutateAsync keeps the same function across renders, so the callbacks below stay stable.
  const { mutateAsync: signOutHere } = useMutation({ mutationFn: signOutNow, meta: { errorToast: true, changesNoData: true } })
  const { mutateAsync: signOutAll } = useMutation({ mutationFn: signOutEverywhereNow, meta: { errorToast: true, changesNoData: true } })

  const signOut = useCallback(async () => {
    if (await wentThrough(signOutHere())) window.location.hash = ''
  }, [signOutHere])

  const signOutEverywhere = useCallback(async () => {
    const yes = await confirm({
      title: 'Sign out everywhere?',
      description:
        'You will be signed out on every device and browser, this one included. Access tokens keep working.',
      confirmLabel: 'Sign out everywhere',
      cancelLabel: 'Cancel',
    })
    if (!yes) return
    if (await wentThrough(signOutAll())) window.location.hash = ''
  }, [signOutAll])

  const value = useMemo<Session>(
    () => ({ user, isAdmin: user.role === 'admin', refresh: () => loadSession(), signOut, signOutEverywhere }),
    [user, signOut, signOutEverywhere],
  )
  return <SessionContext.Provider value={value}>{children}</SessionContext.Provider>
}
