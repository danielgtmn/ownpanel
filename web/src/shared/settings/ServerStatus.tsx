import { Button } from '@ui-sdk/react/button'
import { copyText, StatusBadge } from '../ui/index.ts'
import { appActivityText, appSummary, type AppAvailability } from './apps.ts'
import { activityText, buildSummary, type BuildAvailability } from './builds.ts'

/** A command to run on the server, with a way to copy it. */
export function ServerCommand({ command, label }: { command: string; label: string }) {
  return (
    <div className="server-command">
      <span className="visually-hidden">{label}: </span>
      <code>{command}</code>
      <Button className="copy-button" onClick={() => copyText(command)}>
        Copy<span className="visually-hidden"> the command</span>
      </Button>
    </div>
  )
}

export function BuildsStatus({ info }: { info: BuildAvailability }) {
  const summary = buildSummary(info)
  const activity = activityText(info)
  return (
    <div className="build-status">
      <StatusBadge tone={summary.tone}>{summary.title}</StatusBadge>
      <p className={info.available ? undefined : 'muted'}>{summary.text}</p>
      {activity ? <p className="muted">Right now: {activity}.</p> : null}
    </div>
  )
}

export function AppsStatus({ info }: { info: AppAvailability }) {
  const summary = appSummary(info)
  const activity = appActivityText(info)
  return (
    <div className="build-status">
      <StatusBadge tone={summary.tone}>{summary.title}</StatusBadge>
      <p className={info.available ? undefined : 'muted'}>{summary.text}</p>
      {activity ? <p className="muted">Right now: {activity}.</p> : null}
    </div>
  )
}
