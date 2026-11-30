import { renderToStaticMarkup } from 'react-dom/server'
import { describe, expect, it } from 'vitest'
import type { EnvExample, VariableRow } from './builds.ts'
import { useVariables } from './useVariables.ts'
import { VariablesEditor } from './VariablesEditor.tsx'

function Editor({ rows, example }: { rows: VariableRow[]; example?: EnvExample }) {
  const state = useVariables(() => rows, example, () => {})
  return <VariablesEditor state={state} description="What the build reads." namePlaceholder="API_URL" />
}

describe('the variables editor', () => {
  it('adds the names of the example file as empty rows, said to be skipped when empty', () => {
    const html = renderToStaticMarkup(
      <Editor
        rows={[{ key: 0, name: 'MODE', value: 'dev', secret: false, stored: true }]}
        example={{ path: '.env.example', names: ['MODE', 'API_URL'] }}
      />,
    )
    expect(html.match(/aria-label="API_URL"/g)).toHaveLength(1)
    expect(html.match(/aria-label="MODE"/g)).toHaveLength(1)
    expect(html).toContain('From <code>.env.example</code>')
    expect(html).toContain('Those left empty are not saved.')
    expect(html).toContain('Upload a file')
  })

  it('shows no note without an example file and never a stored secret', () => {
    const html = renderToStaticMarkup(
      <Editor rows={[{ key: 0, name: 'API_KEY', value: '', secret: true, stored: true }]} />,
    )
    expect(html).not.toContain('left empty are not saved')
    expect(html).toContain('placeholder="Unchanged"')
  })
})
