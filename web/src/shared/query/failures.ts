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
      // to the fields.
      errorToast?: ErrorToast
      // For changes the panel saves before it updates the web server: a 502 then means "saved, but not
      // applied yet" and is a warning. Without it a 502 is an error: an outside service (DNS provider,
      // GitHub, a backup target) couldn't be reached and nothing changed.
      notAppliedWarning?: boolean
    }
  }
}

// The toast for a failed change, if the change asked for one (meta.errorToast).
export function showFailure(error: unknown, errorToast: ErrorToast | undefined, notAppliedWarning = false) {
  if (!errorToast) return
  const own = errorToast === true ? undefined : errorToast(error)
  if (own === null) return
  const message = own ?? errorMessage(error)
  if (notAppliedWarning && isSavedButNotApplied(error)) toast.warning(message)
  else toast.error(message)
}

export function createMutationCache(): MutationCache {
  return new MutationCache({
    onError: (error, _variables, _context, mutation) => showFailure(error, mutation.meta?.errorToast, mutation.meta?.notAppliedWarning),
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
