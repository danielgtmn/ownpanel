import { ApiError, isSavedButNotApplied } from '../../shared/api/index.ts'

// The code of the answer when the site was deleted but not everything that should go with it (a database
// that could not be deleted after all): the message says what is left.
export const SITE_DELETED = 'site_deleted'

// What a failed deletion of a site means for its page: gone says the site no longer exists (leave the page),
// warning is what to tell the person then. A failure that is not gone left everything as it was.
export function deleteFailure(error: unknown): { gone: boolean; warning?: string } {
  if (error instanceof ApiError && error.code === SITE_DELETED) return { gone: true, warning: error.message }
  // Saved, but the web server catches up: the site is gone anyway.
  if (isSavedButNotApplied(error)) return { gone: true, warning: (error as ApiError).message }
  return { gone: false }
}
