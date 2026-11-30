import { Button } from '@ui-sdk/react/button'
import { DialogClose } from '@ui-sdk/react/dialog'
import { Field, FieldDescription, FieldError, FieldLabel } from '@ui-sdk/react/field'
import {
  NumberInput,
  NumberInputControl,
  NumberInputDecrement,
  NumberInputGroup,
  NumberInputIncrement,
} from '@ui-sdk/react/number-input'
import { TimeInput } from '@ui-sdk/react/time-input'
import { useState, type FormEvent } from 'react'
import { errorMessage } from '../../shared/api/index.ts'
import { FormDialog } from '../../shared/ui/index.ts'
import type { BackupTarget, Retention, Schedule } from './api.ts'
import { DEFAULT_TIME, MAX_ALERT_DAYS, MAX_KEEP, retentionProblem, retentionText, scheduleProblem } from './rules.ts'

type CountProps = {
  label: string
  before?: string
  unit: [string, string]
  value: number
  max: number
  visibleLabel?: boolean
  description?: string
  onChange: (value: number) => void
}

function Count({ label, before, unit, value, max, visibleLabel, description, onChange }: CountProps) {
  return (
    <Field>
      <FieldLabel className={visibleLabel ? undefined : 'visually-hidden'}>{label}</FieldLabel>
      <div className="backup-count">
        {before ? <span aria-hidden="true">{before}</span> : null}
        <NumberInput
          value={value}
          min={0}
          max={max}
          step={1}
          format={{ useGrouping: false, maximumFractionDigits: 0 }}
          onValueChange={(next) => onChange(next ?? 0)}
        >
          <NumberInputGroup>
            <NumberInputDecrement aria-label={`Fewer ${unit[1]}`} />
            <NumberInputControl />
            <NumberInputIncrement aria-label={`More ${unit[1]}`} />
          </NumberInputGroup>
        </NumberInput>
        <span aria-hidden={visibleLabel ? undefined : true}>{value === 1 ? unit[0] : unit[1]}</span>
      </div>
      {description ? <FieldDescription>{description}</FieldDescription> : null}
    </Field>
  )
}

type Times = { id: number; value: string | null }[]

export type ScheduleChange = { schedule: Schedule | null; retention: Retention | null }

function ScheduleForm({ target, onSubmit }: { target: BackupTarget; onSubmit: (change: ScheduleChange) => Promise<void> }) {
  const [times, setTimes] = useState<Times>(() => target.schedule.times.map((value, id) => ({ id, value })))
  const [nextId, setNextId] = useState(target.schedule.times.length)
  const [alertDays, setAlertDays] = useState(target.schedule.alert_after_days)
  const [keep, setKeep] = useState<Retention>(target.retention)
  const [error, setError] = useState<string | null>(null)
  const [busy, setBusy] = useState(false)

  function setKept(patch: Partial<Retention>) {
    setKeep((current) => ({ ...current, ...patch }))
    setError(null)
  }

  async function submit(event: FormEvent<HTMLFormElement>) {
    event.preventDefault()
    const values = times.map((t) => t.value)
    const problem = scheduleProblem(values, alertDays) ?? retentionProblem(keep)
    if (problem) {
      setError(problem)
      return
    }
    const schedule: Schedule = { times: (values as string[]).sort(), alert_after_days: alertDays }
    const scheduleChanged = JSON.stringify(schedule) !== JSON.stringify({ ...target.schedule, times: [...target.schedule.times].sort() })
    const retentionChanged = JSON.stringify(keep) !== JSON.stringify(target.retention)
    setBusy(true)
    try {
      await onSubmit({ schedule: scheduleChanged ? schedule : null, retention: retentionChanged ? keep : null })
    } catch (caught) {
      setError(errorMessage(caught))
      setBusy(false)
    }
  }

  return (
    <form className="form" onSubmit={submit} noValidate>
      <fieldset className="backup-fieldset">
        <legend>When</legend>
        {times.length === 0 ? (
          <p className="muted">No times: backups only run when you start one.</p>
        ) : (
          <ul className="backup-times">
            {times.map((time, index) => (
              <li key={time.id}>
                <Field>
                  <FieldLabel className="visually-hidden">Time {index + 1}</FieldLabel>
                  <TimeInput
                    hourCycle={24}
                    value={time.value}
                    onValueChange={(value) => {
                      setTimes((current) => current.map((t) => (t.id === time.id ? { ...t, value } : t)))
                      setError(null)
                    }}
                  />
                </Field>
                <Button
                  data-variant="ghost"
                  onClick={() => {
                    setTimes((current) => current.filter((t) => t.id !== time.id))
                    setError(null)
                  }}
                >
                  Remove<span className="visually-hidden"> time {index + 1}</span>
                </Button>
              </li>
            ))}
          </ul>
        )}
        <div>
          <Button
            onClick={() => {
              setTimes((current) => [...current, { id: nextId, value: current.length === 0 ? DEFAULT_TIME : null }])
              setNextId((id) => id + 1)
            }}
          >
            Add a time
          </Button>
        </div>
        <p className="muted backup-fine">Every day, in the server's time zone. A backup starts within a few minutes after its time.</p>
      </fieldset>

      <fieldset className="backup-fieldset">
        <legend>How long backups are kept</legend>
        <Count label="Days with one backup each" before="One backup a day for" unit={['day', 'days']} value={keep.daily} max={MAX_KEEP} onChange={(daily) => setKept({ daily })} />
        <Count label="Weeks with one backup each" before="One backup a week for" unit={['week', 'weeks']} value={keep.weekly} max={MAX_KEEP} onChange={(weekly) => setKept({ weekly })} />
        <Count label="Months with one backup each" before="One backup a month for" unit={['month', 'months']} value={keep.monthly} max={MAX_KEEP} onChange={(monthly) => setKept({ monthly })} />
        <Count label="Newest backups to keep as well" before="And always the newest" unit={['backup', 'backups']} value={keep.last} max={MAX_KEEP} onChange={(last) => setKept({ last })} />
        <p className="muted backup-fine">
          {retentionProblem(keep) ? null : `${retentionText(keep)} `}Older backups are removed after each backup, which frees space at the storage.
        </p>
      </fieldset>

      <Count
        label="Warn after this many days without a backup"
        visibleLabel
        unit={['day', 'days']}
        value={alertDays}
        max={MAX_ALERT_DAYS}
        description="After this many days without a backup that worked, this place is shown as overdue here and noted in the activity log. 0 turns the warning off."
        onChange={(days) => {
          setAlertDays(days)
          setError(null)
        }}
      />

      {error ? (
        <Field invalid>
          <FieldError match>{error}</FieldError>
        </Field>
      ) : null}
      <div className="form-actions">
        <DialogClose disabled={busy}>Cancel</DialogClose>
        <Button type="submit" data-variant="solid" disabled={busy}>
          {busy ? 'Saving…' : 'Save'}
        </Button>
      </div>
    </form>
  )
}

type ScheduleDialogProps = {
  target: BackupTarget | null
  onClose: () => void
  onSubmit: (change: ScheduleChange) => Promise<void>
}

export function ScheduleDialog({ target, onClose, onSubmit }: ScheduleDialogProps) {
  // The last target stays in the dialog while it fades out after closing.
  const [shown, setShown] = useState(target)
  if (target !== null && target !== shown) setShown(target)
  return (
    <FormDialog
      open={target !== null}
      onOpenChange={(open) => {
        if (!open) onClose()
      }}
      title="Schedule and keeping"
      description={shown ? `When ${shown.name} gets a backup, and which ones stay there.` : ''}
    >
      {shown ? <ScheduleForm target={shown} onSubmit={onSubmit} /> : null}
    </FormDialog>
  )
}
