import { Button } from '@ui-sdk/react/button'
import { DialogClose } from '@ui-sdk/react/dialog'
import { Field, FieldDescription, FieldLabel } from '@ui-sdk/react/field'
import { Input } from '@ui-sdk/react/input'
import { Select, SelectContent, SelectItem, SelectTrigger, SelectValue } from '@ui-sdk/react/select'
import { toast } from '@ui-sdk/react/toast'
import { useState, type FormEvent } from 'react'
import { errorMessage } from '../../shared/api/index.ts'
import { useMutation, useQuery } from '../../shared/query/index.ts'
import { FormDialog } from '../../shared/ui/index.ts'
import { databasesKey, linkDatabase, listAppSites, listDatabases } from './api.ts'
import { DEFAULT_VARIABLE, FIELDS, linkVars, type VarRow } from './rules.ts'
import type { Database } from './types.ts'

const KEEP = '+keep' // no database is named so

type Props = {
  open: boolean
  onOpenChange: (open: boolean) => void
  db: Database
}

export function LinkForm({ db, onDone }: { db: Database; onDone: () => void }) {
  const sites = useQuery({ queryKey: ['databases', 'app-sites'], queryFn: ({ signal }) => listAppSites(signal) })
  const linked = new Set(db.links.map((l) => l.site))
  const choices = (sites.data ?? []).filter((s) => !linked.has(s))
  const [site, setSite] = useState('')
  const [rows, setRows] = useState<VarRow[]>([{ name: DEFAULT_VARIABLE, field: 'url' }])
  const [error, setError] = useState<string | null>(null)
  // The other databases of the same engine the chosen app uses: it can move from one of them to this one.
  const all = useQuery({ queryKey: databasesKey, queryFn: ({ signal }) => listDatabases(signal) })
  const link = useMutation({
    mutationFn: (v: { site: string; vars: Record<string, string>; replace: string }) => linkDatabase(db.name, v.site, v.vars, v.replace),
  })
  const chosen = site || choices[0] || ''
  const current = (all.data?.databases ?? []).flatMap((d) =>
    d.name !== db.name && d.engine === db.engine ? d.links.filter((l) => l.site === chosen).map((l) => ({ db: d.name, vars: l.vars })) : [],
  )
  // KEEP adds this database next to the ones it uses; moving is the default, an app mostly uses one.
  const [move, setMove] = useState<string | null>(null)
  const replace = move ?? current[0]?.db ?? KEEP
  const moving = current.find((c) => c.db === replace)

  async function submit(event: FormEvent<HTMLFormElement>) {
    event.preventDefault()
    if (!chosen) return setError('Choose an app.')
    let vars: Record<string, string> = {}
    if (!moving) {
      const got = linkVars(rows)
      if ('error' in got) return setError(got.error)
      vars = got.vars
    }
    setError(null)
    try {
      await link.mutateAsync({ site: chosen, vars, replace: moving ? moving.db : '' })
      toast.success(moving ? `${chosen} runs with ${db.name} now instead of ${moving.db}.` : `${chosen} is linked and runs with the database.`)
      onDone()
    } catch (err) {
      setError(errorMessage(err))
    }
  }

  function setRow(i: number, row: Partial<VarRow>) {
    setRows((current) => current.map((r, j) => (j === i ? { ...r, ...row } : r)))
    setError(null)
  }

  return (
    <form className="form" onSubmit={submit} noValidate>
      <Field name="site">
        <FieldLabel>App</FieldLabel>
        {sites.status === 'pending' ? <p className="muted">Loading your apps…</p> : null}
        {sites.status === 'error' ? <p className="form-error">{errorMessage(sites.error)}</p> : null}
        {sites.status === 'success' && choices.length === 0 ? (
          <p className="muted">No other site of yours runs as an app.</p>
        ) : null}
        {choices.length > 0 ? (
          <Select
            value={chosen}
            onValueChange={(v) => {
              if (!v) return
              setSite(v as string)
              setMove(null)
              setError(null)
            }}
          >
            <SelectTrigger>
              <SelectValue />
            </SelectTrigger>
            <SelectContent>
              {choices.map((s) => (
                <SelectItem key={s} value={s}>
                  {s}
                </SelectItem>
              ))}
            </SelectContent>
          </Select>
        ) : null}
      </Field>
      {current.length > 0 ? (
        <Field name="move">
          <FieldLabel>Database it uses now</FieldLabel>
          <Select value={replace} onValueChange={(v) => v && setMove(v as string)}>
            <SelectTrigger>
              <SelectValue />
            </SelectTrigger>
            <SelectContent>
              {current.map((c) => (
                <SelectItem key={c.db} value={c.db}>
                  Switch from {c.db} to {db.name}
                </SelectItem>
              ))}
              <SelectItem value={KEEP}>Keep it and add {db.name} too</SelectItem>
            </SelectContent>
          </Select>
          {moving ? (
            <FieldDescription>
              {chosen} gets {db.name} in the same variables ({Object.keys(moving.vars).sort().join(', ')}) and starts again once.{' '}
              {moving.db} and its data stay; its content is not copied over.
            </FieldDescription>
          ) : null}
        </Field>
      ) : null}
      {moving ? null : (
      <fieldset className="database-vars">
        <legend>Variables the app gets</legend>
        <p className="muted">Most apps read the connection address from one variable. Some want its parts one by one.</p>
        {rows.map((row, i) => (
          <div className="database-var" key={i}>
            <Field name={`var-${i}`}>
              <FieldLabel>Variable</FieldLabel>
              <Input value={row.name} autoComplete="off" spellCheck={false} onValueChange={(v) => setRow(i, { name: v.toUpperCase() })} />
            </Field>
            <Field name={`field-${i}`}>
              <FieldLabel>Holds</FieldLabel>
              <Select value={row.field} onValueChange={(v) => v && setRow(i, { field: v as string })}>
                <SelectTrigger>
                  <SelectValue />
                </SelectTrigger>
                <SelectContent>
                  {FIELDS.map((f) => (
                    <SelectItem key={f.value} value={f.value}>
                      {f.label}
                    </SelectItem>
                  ))}
                </SelectContent>
              </Select>
            </Field>
            {rows.length > 1 ? (
              <Button className="database-var-remove" onClick={() => setRows((r) => r.filter((_, j) => j !== i))}>
                Remove<span className="visually-hidden"> {row.name || 'variable'}</span>
              </Button>
            ) : null}
          </div>
        ))}
        {rows.length < 8 ? (
          <Button onClick={() => setRows((r) => [...r, { name: '', field: 'host' }])}>Add a variable</Button>
        ) : null}
        <FieldDescription>Variables that hold the password are kept secret.</FieldDescription>
      </fieldset>
      )}
      {error ? (
        <p className="form-error" role="alert">
          {error}
        </p>
      ) : null}
      <div className="form-actions">
        <DialogClose disabled={link.isPending}>Cancel</DialogClose>
        <Button type="submit" data-variant="solid" disabled={link.isPending || !chosen}>
          {link.isPending ? (moving ? 'Switching…' : 'Linking…') : moving ? 'Switch database' : 'Link app'}
        </Button>
      </div>
    </form>
  )
}

export function LinkDialog({ open, onOpenChange, db }: Props) {
  return (
    <FormDialog
      open={open}
      onOpenChange={onOpenChange}
      title={`Link an app to ${db.name}`}
      description="The app starts again with the connection in its variables, without a break for visitors."
    >
      <LinkForm db={db} onDone={() => onOpenChange(false)} />
    </FormDialog>
  )
}
