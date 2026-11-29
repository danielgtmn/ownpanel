import { renderToStaticMarkup } from 'react-dom/server'
import { describe, expect, it } from 'vitest'
import { splitActions, type MoreAction } from './moreActions.ts'
import { RowActions } from './RowActions.tsx'

describe('row actions', () => {
  it('shows the common actions and a More button named after the row', () => {
    const html = renderToStaticMarkup(
      <RowActions subject="info@example.com" more={[{ id: 'limits', label: 'Limits', onSelect: () => {} }]}>
        <button type="button">Set password</button>
      </RowActions>,
    )
    expect(html).toContain('Set password')
    expect(html).toContain('More<span class="visually-hidden"> for info@example.com</span>')
    expect(html).toContain('aria-haspopup="menu"')
  })

  it('has no More button without rare actions', () => {
    const html = renderToStaticMarkup(<RowActions subject="x" more={[]} />)
    expect(html).not.toContain('More')
  })

  it('puts destructive actions last, in their given order', () => {
    const more: MoreAction[] = [
      { id: 'delete', label: 'Delete', destructive: true },
      { id: 'a', label: 'A' },
      { id: 'b', label: 'B' },
    ]
    const { safe, destructive } = splitActions(more)
    expect(safe.map((action) => action.id)).toEqual(['a', 'b'])
    expect(destructive.map((action) => action.id)).toEqual(['delete'])
  })
})
