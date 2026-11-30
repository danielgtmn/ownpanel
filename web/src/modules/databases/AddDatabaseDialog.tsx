import { Button } from '@ui-sdk/react/button'
import { DialogClose } from '@ui-sdk/react/dialog'
import { Field, FieldDescription, FieldError, FieldLabel } from '@ui-sdk/react/field'
import { Input } from '@ui-sdk/react/input'
import { Select, SelectContent, SelectItem, SelectTrigger, SelectValue } from '@ui-sdk/react/select'
import { useState, type FormEvent } from 'react'
import { errorMessage } from '../../shared/api/index.ts'
import { ADD } from '../../shared/areas/index.ts'
import { FormDialog } from '../../shared/ui/index.ts'
import { engineNote, nameError } from './rules.ts'
import type { DatabaseList, NewDatabase } from './types.ts'

type Props = {
  open: boolean
  onOpenChange: (open: boolean) => void
  list: DatabaseList
  onSubmit: (db: NewDatabase) => Promise<void>
}

function AddForm({ list, onSubmit }: { list: DatabaseList; onSubmit: (db: NewDatabase) => Promise<void> }) {
  const [engineName, setEngineName] = useState(list.engines[0]?.name ?? 'postgres')
  const engine = list.engines.find((e) => e.name === engineName) ?? list.engines[0]
  const [name, setName] = useState('')
  const [major, setMajor] = useState(engine?.majors[0] ?? '')
  const note = engine ? engineNote(engine.name) : null
  const [size, setSize] = useState('')
  const [errors, setErrors] = useState<{ name?: string; size?: string; form?: string }>({})
  const [busy, setBusy] = useState(false)

  async function submit(event: FormEvent<HTMLFormElement>) {
    event.preventDefault()
    const found: typeof errors = {}
    const bad = nameError(name)
    if (bad) found.name = bad
    let dataMB = 0
    if (size.trim()) {
      dataMB = Number(size.trim())
      if (!Number.isInteger(dataMB) || dataMB < 16) found.size = 'Enter a whole number of MB, at least 16.'
      else if (list.max_data_mb && dataMB > list.max_data_mb) found.size = `There is room for at most ${list.max_data_mb} MB.`
    }
    if (found.name || found.size) {
      setErrors(found)
      return
    }
    setErrors({})
    setBusy(true)
    try {
      await onSubmit({ name: name.trim(), engine: engine?.name ?? 'postgres', major, data_mb: dataMB })
    } catch (err) {
      setErrors({ form: errorMessage(err) })
      setBusy(false)
    }
  }

  return (
    <form className="form" onSubmit={submit} noValidate>
      <Field name="name" invalid={errors.name ? true : undefined}>
        <FieldLabel>Name</FieldLabel>
        <Input
          value={name}
          autoComplete="off"
          spellCheck={false}
          placeholder="shop-db"
          autoFocus
          onValueChange={(value) => {
            setName(value)
            setErrors((e) => ({ ...e, name: undefined, form: undefined }))
          }}
        />
        <FieldDescription>Lower-case letters, digits and -. A site can't have the same name.</FieldDescription>
        {errors.name ? <FieldError match>{errors.name}</FieldError> : null}
      </Field>
      {list.engines.length > 1 ? (
        <Field name="engine">
          <FieldLabel>Kind</FieldLabel>
          <Select
            value={engineName}
            onValueChange={(value) => {
              if (!value) return
              const next = list.engines.find((e) => e.name === value)
              setEngineName(value as string)
              setMajor(next?.majors[0] ?? '')
            }}
          >
            <SelectTrigger>
              <SelectValue>{engine?.label}</SelectValue>
            </SelectTrigger>
            <SelectContent>
              {list.engines.map((e) => (
                <SelectItem key={e.name} value={e.name}>
                  {e.label}
                </SelectItem>
              ))}
            </SelectContent>
          </Select>
          {note ? <FieldDescription>{note}</FieldDescription> : null}
        </Field>
      ) : null}
      {engine ? (
        <Field name="major">
          <FieldLabel>Version of {engine.label}</FieldLabel>
          <Select value={major} onValueChange={(value) => value && setMajor(value as string)}>
            <SelectTrigger>
              <SelectValue />
            </SelectTrigger>
            <SelectContent>
              {engine.majors.map((m) => (
                <SelectItem key={m} value={m}>
                  {engine.label} {m}
                </SelectItem>
              ))}
            </SelectContent>
          </Select>
        </Field>
      ) : null}
      <Field name="size" invalid={errors.size ? true : undefined}>
        <FieldLabel>Size in MB</FieldLabel>
        <Input
          value={size}
          inputMode="numeric"
          autoComplete="off"
          placeholder={list.default_data_mb ? String(list.default_data_mb) : ''}
          onValueChange={(value) => {
            setSize(value)
            setErrors((e) => ({ ...e, size: undefined, form: undefined }))
          }}
        />
        <FieldDescription>
          How much data it may keep. Empty takes {list.default_data_mb ? `${list.default_data_mb} MB` : 'the usual size'}
          {list.max_data_mb ? `; at most ${list.max_data_mb} MB` : ''}.
        </FieldDescription>
        {errors.size ? <FieldError match>{errors.size}</FieldError> : null}
      </Field>
      {errors.form ? (
        <p className="form-error" role="alert">
          {errors.form}
        </p>
      ) : null}
      <div className="form-actions">
        <DialogClose disabled={busy}>Cancel</DialogClose>
        <Button type="submit" data-variant="solid" disabled={busy}>
          {busy ? 'Adding…' : ADD.database}
        </Button>
      </div>
    </form>
  )
}

export function AddDatabaseDialog({ open, onOpenChange, list, onSubmit }: Props) {
  return (
    <FormDialog
      open={open}
      onOpenChange={onOpenChange}
      title={ADD.database}
      description="A database runs on this server next to your apps. Only apps you link to it can reach it."
    >
      <AddForm list={list} onSubmit={onSubmit} />
    </FormDialog>
  )
}
