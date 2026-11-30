import { MutationCache } from '@tanstack/react-query'
import { toast } from '@ui-sdk/react/toast'
import { errorMessage, isSavedButNotApplied } from '../api/index.ts'

export type ErrorToast = true | ((error: unknown) => string | null | undefined)

declare module '@tanstack/react-query' {
  interface Register {
    mutationMeta: {
      // Shows a failure of this change as a toast: `true` with the server's message, or a function for
      // a message of its own (undefined for the server's message, null for no toast, e.g. when the
      // sign-in screen takes over). Leave it out for changes made in a form, which show the failure next
      // to the fields. "Saved, but not applied yet" (a 502 the server marks so) is a warning.
      errorToast?: ErrorToast
      // For a change that alters no data on the pages (signing out): nothing loads again afterwards.
      changesNoData?: boolean
    }
  }
}

// The page a failure belongs to: the module and the item of the address (#/sites/shop/settings → sites/shop),
// so switching tabs keeps it and opening another page drops it.
export function pageOf(hash: string): string {
  return hash.replace(/^#\/?/, '').split('?')[0].split('/').slice(0, 2).join('/')
}

// The failures on screen, by toast id, with the page they belong to.
const shownFailures = new Map<string, string>()
let watching = false

// Drops the failures of other pages: a failed change is about the page it was made on, and must not follow the
// person to an unrelated one.
export function dropFailuresOfOtherPages(hash: string) {
  const page = pageOf(hash)
  for (const [id, of] of shownFailures) {
    if (of === page) continue
    toast.dismiss(id)
    shownFailures.delete(id)
  }
}

function watchPages() {
  if (watching || typeof window === 'undefined') return
  watching = true
  window.addEventListener('hashchange', () => dropFailuresOfOtherPages(window.location.hash))
}

// The toast for a failed change, if the change asked for one (meta.errorToast).
export function showFailure(error: unknown, errorToast: ErrorToast | undefined) {
  if (!errorToast) return
  const own = errorToast === true ? undefined : errorToast(error)
  if (own === null) return
  const message = own ?? errorMessage(error)
  // A toast that closes by itself (its time ran out, the person closed it) is no longer on screen.
  const onDismiss = () => {
    if (typeof id === 'string') shownFailures.delete(id)
  }
  const id = isSavedButNotApplied(error) ? toast.warning(message, { onDismiss }) : toast.error(message, { onDismiss })
  if (typeof window === 'undefined' || typeof id !== 'string') return
  watchPages()
  shownFailures.set(id, pageOf(window.location.hash))
}

// `refresh` runs after every change, also a failed one (it may have changed something, or shown that
// what is on screen is outdated); the change counts as done once it has finished.
export function createMutationCache(refresh: () => Promise<unknown> = () => Promise.resolve()): MutationCache {
  return new MutationCache({
    onError: (error, _variables, _context, mutation) => showFailure(error, mutation.meta?.errorToast),
    onSettled: (_data, _error, _variables, _context, mutation) => (mutation.meta?.changesNoData ? undefined : refresh()),
  })
}

// For a change whose failure the mutation shows itself (meta.errorToast): true if it went through,
// false if it failed (the toast is already on screen). Use it instead of try/catch around mutateAsync.
export function wentThrough(change: Promise<unknown>): Promise<boolean> {
  return change.then(
    () => true,
    () => false,
  )
}
