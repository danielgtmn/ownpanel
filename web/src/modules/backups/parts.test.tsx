import { Checkbox } from '@ui-sdk/react/checkbox'
import { Field } from '@ui-sdk/react/field'
import { isValidElement, type ReactElement, type ReactNode } from 'react'
import { beforeEach, describe, expect, it, vi } from 'vitest'
import type { BackupPart } from './api.ts'
import { PartsChoice } from './PartsChoice.tsx'
import { initialParts } from './rules.ts'

const request = vi.hoisted(() => vi.fn())
vi.mock('../../shared/api/index.ts', () => ({ request, encodeSegment: encodeURIComponent }))

const { addTarget, getBackups, updateTarget } = await import('./api.ts')

type Props = { children?: ReactNode; checked?: boolean; disabled?: boolean; onCheckedChange?: (checked: boolean) => void }

function elements(node: ReactNode): ReactElement<Props>[] {
  if (Array.isArray(node)) return node.flatMap(elements)
  if (!isValidElement<Props>(node)) return []
  return [node, ...elements(node.props.children)]
}

// The checkbox of one part, as PartsChoice draws it. The tests run without a
// browser page, so the box is "clicked" by calling what a click calls.
function box(tree: ReactNode, part: BackupPart): ReactElement<Props> {
  const field = elements(tree).find((element) => element.type === Field && element.key === part)
  const checkbox = elements(field?.props.children).find((element) => element.type === Checkbox)
  if (!checkbox) throw new Error(`no checkbox for ${part}`)
  return checkbox
}

beforeEach(() => {
  request.mockReset()
})

describe('choosing what is backed up', () => {
  it('unticking the certificates leaves the other parts', () => {
    const onChange = vi.fn()
    const tree = PartsChoice({ value: initialParts(null), onChange })
    const certificates = box(tree, 'certificates')
    expect(certificates.props.checked).toBe(true)
    certificates.props.onCheckedChange?.(false)
    expect(onChange).toHaveBeenCalledWith(['panel', 'sites', 'mail'])
  })

  it('ticking a part puts it back in its place', () => {
    const onChange = vi.fn()
    box(PartsChoice({ value: ['panel', 'mail'], onChange }), 'sites').props.onCheckedChange?.(true)
    expect(onChange).toHaveBeenCalledWith(['panel', 'sites', 'mail'])
  })

  it('never lets the panel settings be unticked', () => {
    const panel = box(PartsChoice({ value: [], onChange: () => {} }), 'panel')
    expect(panel.props.checked).toBe(true)
    expect(panel.props.disabled).toBe(true)
  })

  it('focuses the first part that can be chosen when asked to', () => {
    const tree = PartsChoice({ value: ['panel'], autoFocus: true, onChange: () => {} })
    expect((box(tree, 'sites').props as { autoFocus?: boolean }).autoFocus).toBe(true)
    expect((box(tree, 'mail').props as { autoFocus?: boolean }).autoFocus).toBeUndefined()
  })
})

describe('the requests', () => {
  const settings = { type: 'sftp' as const, addr: 'backup.example.com:22', user: 'backup', host_keys: [], root: '' }

  it('set up a new place with the full list of parts, never a missing one', async () => {
    request.mockResolvedValue({ target: {} })
    await addTarget({ name: 'Offsite', settings, parts: initialParts(null) })
    expect(request).toHaveBeenCalledWith('/backups/targets', {
      method: 'POST',
      body: { name: 'Offsite', settings, parts: ['panel', 'sites', 'mail', 'certificates'] },
    })
  })

  it('set up a new place with what was left after unticking', async () => {
    request.mockResolvedValue({ target: {} })
    let parts = initialParts(null)
    box(PartsChoice({ value: parts, onChange: (next) => (parts = next) }), 'certificates').props.onCheckedChange?.(false)
    await addTarget({ name: 'Offsite', settings, parts })
    expect(request.mock.calls[0][1].body.parts).toEqual(['panel', 'sites', 'mail'])
  })

  it('send parts this page does not know back unchanged', async () => {
    request.mockResolvedValue({})
    await updateTarget('t1', { parts: ['panel', 'calendars'] })
    expect(request).toHaveBeenCalledWith('/backups/targets/t1', { method: 'PATCH', body: { parts: ['panel', 'calendars'] } })
  })

  it('read a missing list as everything and an empty one as the panel settings only', async () => {
    const target = { id: 't1', schedule: { times: null } }
    request.mockResolvedValue({ targets: [{ ...target, parts: null }, { ...target, parts: [] }, { ...target, parts: ['panel', 'calendars'] }] })
    const status = await getBackups()
    expect(status.targets.map((t) => t.parts)).toEqual([['panel', 'sites', 'mail', 'certificates'], [], ['panel', 'calendars']])
    expect(status.targets.map((t) => initialParts(t))).toEqual([['panel', 'sites', 'mail', 'certificates'], ['panel'], ['panel']])
  })
})
