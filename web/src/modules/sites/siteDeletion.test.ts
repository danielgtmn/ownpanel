import { describe, expect, it } from 'vitest'
import { ApiError } from '../../shared/api/index.ts'
import { deleteFailure } from './siteDeletion.ts'

describe('a failed deletion of a site', () => {
  it('leaves the page and says what was kept when the site is gone', () => {
    const kept = new ApiError(409, 'The site was deleted, but the database shop-db (busy) was kept.', 'site_deleted')
    expect(deleteFailure(kept)).toEqual({ gone: true, warning: 'The site was deleted, but the database shop-db (busy) was kept.' })
    expect(deleteFailure(new ApiError(502, 'Saved, but not applied.', 'not_applied'))).toEqual({ gone: true, warning: 'Saved, but not applied.' })
  })

  it('stays on the page when nothing was deleted', () => {
    expect(deleteFailure(new ApiError(409, 'Other apps use the database shop-db too.'))).toEqual({ gone: false })
    expect(deleteFailure(new Error('offline'))).toEqual({ gone: false })
  })
})
