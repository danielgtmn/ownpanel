import { Button } from '@ui-sdk/react/button'
import { Checkbox, CheckboxIndicator } from '@ui-sdk/react/checkbox'
import { Field, FieldDescription, FieldLabel } from '@ui-sdk/react/field'
import { FileInput, FileInputTrigger } from '@ui-sdk/react/file-input'
import { Input } from '@ui-sdk/react/input'
import {
  SegmentedControl,
  SegmentedControlIndicator,
  SegmentedControlItem,
} from '@ui-sdk/react/segmented-control'
import { Textarea } from '@ui-sdk/react/textarea'
import type { ClipboardEvent, ReactNode } from 'react'
import type { VariableRow } from './builds.ts'
import type { VariablesState, VariablesView } from './useVariables.ts'
import { looksLikeVariables, MAX_VARIABLES_FILE_BYTES } from './variables.ts'

type Props = {
  state: VariablesState
  /** What the variables are for and how secrets are kept. */
  description: ReactNode
  namePlaceholder: string
}

/** The variables of a build or a running app: rows, or the same as text; pasted or uploaded lines become rows. */
export function VariablesEditor({ state, description, namePlaceholder }: Props) {
  const { rows, view } = state

  function change(key: number, patch: Partial<VariableRow>) {
    state.setRows((list) => list.map((row) => (row.key === key ? { ...row, ...patch } : row)))
  }

  function paste(event: ClipboardEvent<HTMLFieldSetElement>) {
    if (view !== 'rows') return
    const text = event.clipboardData.getData('text/plain')
    const target = event.target instanceof Element ? event.target : null
    const intoValue = target?.closest('.variable-value') != null
    if (!looksLikeVariables(text, intoValue)) return
    event.preventDefault()
    const key = target?.closest('[data-row-key]')?.getAttribute('data-row-key')
    state.importText(text, key == null ? undefined : Number(key))
  }

  async function upload(file: File) {
    const text = await file.text()
    if (text.includes('\0')) {
      state.refuse('That file isn’t text. Choose a file with lines like NAME=value.')
      return
    }
    state.importText(text)
  }

  const suggestedFrom = rows.find((row) => row.suggested && row.value === '')?.suggested

  return (
    <fieldset className="build-variables" onPaste={paste}>
      <legend>Variables</legend>
      <p className="muted">{description}</p>
      <div className="variables-tools">
        <SegmentedControl
          aria-label="Show the variables as"
          value={view}
          onValueChange={(next: VariablesView | null, details) => {
            if (!next || !state.switchView(next)) details.cancel()
          }}
        >
          <SegmentedControlIndicator />
          <SegmentedControlItem value="rows">List</SegmentedControlItem>
          <SegmentedControlItem value="text">Text</SegmentedControlItem>
        </SegmentedControl>
        <span className="muted variables-notice" role="status">
          {state.notice}
        </span>
      </div>
      {view === 'rows' ? (
        <>
          {rows.map((row) => (
            <div
              key={row.key}
              className="build-variable"
              role="group"
              aria-label={row.name || 'New variable'}
              data-row-key={row.key}
            >
              <Field name={`name-${row.key}`}>
                <FieldLabel>Name</FieldLabel>
                <Input
                  value={row.name}
                  autoComplete="off"
                  autoCapitalize="characters"
                  spellCheck={false}
                  placeholder={namePlaceholder}
                  onValueChange={(value) => change(row.key, { name: value.toUpperCase() })}
                />
              </Field>
              <Field name={`value-${row.key}`} className="variable-value">
                <FieldLabel>Value</FieldLabel>
                <Input
                  value={row.value}
                  type={row.secret ? 'password' : 'text'}
                  autoComplete="off"
                  spellCheck={false}
                  placeholder={row.stored && row.secret ? 'Unchanged' : row.suggested ? 'Optional' : ''}
                  onValueChange={(value) => change(row.key, { value })}
                />
              </Field>
              <Field className="build-variable-secret">
                <Checkbox
                  checked={row.secret}
                  disabled={row.stored && row.secret}
                  onCheckedChange={(next) => change(row.key, { secret: next === true })}
                >
                  <CheckboxIndicator />
                </Checkbox>
                <FieldLabel>Secret</FieldLabel>
              </Field>
              <Button onClick={() => state.setRows((list) => list.filter((r) => r.key !== row.key))}>
                Remove<span className="visually-hidden"> {row.name || 'the new variable'}</span>
              </Button>
              {row.suggested ? (
                <p className="muted build-variable-from">
                  From <code>{row.suggested}</code>
                </p>
              ) : null}
            </div>
          ))}
          {suggestedFrom ? (
            <p className="muted">
              Names from <code>{suggestedFrom}</code> in the repository were added. Those left empty are not saved.
            </p>
          ) : null}
          <div className="variables-actions">
            <Button
              onClick={() =>
                state.setRows((list) => [
                  ...list,
                  { key: list.reduce((max, r) => Math.max(max, r.key), -1) + 1, name: '', value: '', secret: false, stored: false },
                ])
              }
            >
              Add variable
            </Button>
            <FileInput
              value={[]}
              maxSize={MAX_VARIABLES_FILE_BYTES}
              onValueChange={(files) => {
                if (files[0]) void upload(files[0])
              }}
              onReject={() => state.refuse('That file is too large: a file of variables can have up to 256 KB.')}
            >
              <FileInputTrigger>Upload a file</FileInputTrigger>
            </FileInput>
          </div>
          <p className="muted">
            Paste lines like NAME=value into any field, or upload a file of them, to add several at once. Nothing is
            saved until you choose Save.
          </p>
        </>
      ) : (
        <Field name="variables-text">
          <FieldLabel>Variables as text</FieldLabel>
          <Textarea
            value={state.text}
            rows={Math.min(16, Math.max(4, state.text.split('\n').length + 1))}
            autoComplete="off"
            autoCapitalize="none"
            spellCheck={false}
            placeholder={'API_URL=https://example.com\nMODE=production'}
            onValueChange={state.setText}
          />
          <FieldDescription>
            One variable per line, as NAME=value. Secret values are never shown: a secret stays NAME= and keeps its value
            unless you type a new one. Removing a line removes the variable.
          </FieldDescription>
        </Field>
      )}
      {state.problem ? (
        <p className="form-error" role="alert">
          {state.problem}
        </p>
      ) : null}
    </fieldset>
  )
}
