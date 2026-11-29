import { describe, expect, it } from 'vitest'
import { pageForQuery, selectedSettingsPage } from './pages.ts'

describe('settings sub-pages', () => {
  it('picks the sub-page from the address', () => {
    expect(selectedSettingsPage(undefined)).toBe('server')
    expect(selectedSettingsPage('mail')).toBe('mail')
    expect(selectedSettingsPage('updates')).toBe('updates')
    expect(selectedSettingsPage('nope')).toBeUndefined()
  })

  it('sends links made before the sub-pages to the right one', () => {
    expect(pageForQuery(new URLSearchParams('mail=1'))).toBe('mail')
    expect(pageForQuery(new URLSearchParams('mail=name'))).toBe('mail')
    expect(pageForQuery(new URLSearchParams('connect=1'))).toBe('services')
    expect(pageForQuery(new URLSearchParams('github=created&code=x&state=y'))).toBe('services')
    expect(pageForQuery(new URLSearchParams(''))).toBeUndefined()
  })
})
