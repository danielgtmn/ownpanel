import { useState } from 'react'
import type { EnvExample, VariableRow } from './builds.ts'
import {
  addSuggestions,
  mergeSummary,
  mergeVariables,
  parseEnvText,
  parseErrorsText,
  rowsFromText,
  rowsToText,
  savedRows,
} from './variables.ts'

export type VariablesView = 'rows' | 'text'

/**
 * The state of a variables editor, kept by the form that saves it. `example` adds the names of the repository's
 * example file once, as soon as it is known and the rows are shown; `accept` says which names can be variables there.
 */
export function useVariables(
  initial: () => VariableRow[],
  example: EnvExample | null | undefined,
  onEdit: () => void,
  accept?: (name: string) => boolean,
) {
  const [rows, setRowsState] = useState<VariableRow[]>(initial)
  const [view, setView] = useState<VariablesView>('rows')
  const [text, setTextState] = useState('')
  const [problem, setProblem] = useState<string | null>(null)
  const [notice, setNotice] = useState<string | null>(null)
  const [suggested, setSuggested] = useState<EnvExample | null>(null)

  if (example && example.names.length > 0 && suggested === null && view === 'rows') {
    setSuggested(example)
    setRowsState((list) => addSuggestions(list, example, accept))
  }

  function edited() {
    setProblem(null)
    onEdit()
  }

  function setRows(update: (rows: VariableRow[]) => VariableRow[]) {
    setRowsState(update)
    setNotice(null)
    edited()
  }

  function setText(next: string) {
    setTextState(next)
    edited()
  }

  /** Merges variables text (pasted or from a file) into the rows; `replace` is the empty row it was pasted in. */
  function importText(input: string, replace?: number) {
    const parsed = parseEnvText(input)
    edited()
    if (parsed.errors.length) {
      setNotice(null)
      setProblem(parseErrorsText(parsed.errors))
      return
    }
    if (parsed.entries.length === 0) {
      setNotice('No variables found.')
      return
    }
    const merged = mergeVariables(rows, parsed.entries, replace)
    setRowsState(merged.rows)
    setNotice(mergeSummary(merged))
  }

  /** Switches between the rows and the text; false (and the problem shown) when the text can't be read. */
  function switchView(next: VariablesView): boolean {
    if (next === view) return true
    setNotice(null)
    if (next === 'text') {
      setTextState(rowsToText(rows))
      setProblem(null)
      setView('text')
      return true
    }
    const result = rowsFromText(text, rows)
    if ('errors' in result) {
      setProblem(parseErrorsText(result.errors))
      return false
    }
    setRowsState(result.rows)
    setProblem(null)
    setView('rows')
    return true
  }

  /** The rows to check and save, also from the text view; null while the text can't be read. */
  function rowsForSave(): VariableRow[] | null {
    if (view === 'rows') return savedRows(rows)
    const result = rowsFromText(text, rows)
    if ('errors' in result) {
      setProblem(parseErrorsText(result.errors))
      return null
    }
    return savedRows(result.rows)
  }

  /** Says why a file or a paste couldn't be used. */
  function refuse(message: string) {
    setNotice(null)
    setProblem(message)
  }

  return {
    rows,
    setRows,
    view,
    switchView,
    text,
    setText,
    problem,
    refuse,
    notice,
    importText,
    rowsForSave,
  }
}

export type VariablesState = ReturnType<typeof useVariables>
