import { Dialog } from '@ui-sdk/react/dialog'
import { renderToStaticMarkup } from 'react-dom/server'
import { describe, expect, it } from 'vitest'
import { DeleteForm } from './DeleteSiteDialog.tsx'

describe('deleting a site with databases', () => {
  it('offers the databases only it uses and says which stay', () => {
    const html = renderToStaticMarkup(
      <Dialog open>
        <DeleteForm
        pending={false}
        onDelete={() => {}}
        databases={[
          { name: 'shop-db', engine_label: 'PostgreSQL', only: true, can_delete: true },
          { name: 'shared-db', engine_label: 'PostgreSQL', only: false, can_delete: false },
        ]}
        />
      </Dialog>,
    )
    expect(html).toContain('Delete shop-db too')
    expect(html).not.toContain('Delete shared-db too')
    expect(html).toContain('shared-db stays')
    expect(html).toContain('other apps use it too')
    // Nothing is ticked at first: data goes only when asked.
    expect(html).toContain('>Delete site<')
  })

  it('gives the reason each database stays, in the right number', () => {
    const html = renderToStaticMarkup(
      <Dialog open>
        <DeleteForm
          pending={false}
          onDelete={() => {}}
          databases={[
            { name: 'a-db', engine_label: 'PostgreSQL', only: false, can_delete: false },
            { name: 'b-db', engine_label: 'PostgreSQL', only: false, can_delete: false },
            { name: 'c-db', engine_label: 'MongoDB', only: true, can_delete: false },
          ]}
        />
      </Dialog>,
    )
    expect(html).toContain('a-db and b-db stay: other apps use them too.')
    expect(html).toContain('c-db stays: you can&#x27;t delete it.')
  })
})
