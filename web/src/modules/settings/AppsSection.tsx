import { Button } from '@ui-sdk/react/button'
import { errorMessage } from '../../shared/api/index.ts'
import { useResource } from '../../shared/hooks/index.ts'
import { LoadingState, Section, StatusBadge } from '../../shared/ui/index.ts'
import { appActivityText, appSummary, getAppAvailability, type AppAvailability } from './apps.ts'

const TITLE = 'Running apps'
const DESCRIPTION = 'Whether this server can run sites that come with a program of their own.'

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

export function AppsSection() {
  const status = useResource(() => getAppAvailability(), 'app status')
  return (
    <Section title={TITLE} description={DESCRIPTION}>
      {status.status === 'loading' ? <LoadingState label="Checking…" /> : null}
      {status.status === 'error' ? (
        <div className="notice update-check-failed">
          <span>{errorMessage(status.error)}</span>
          <Button onClick={status.retry}>Try again</Button>
        </div>
      ) : null}
      {status.status === 'ready' ? <AppsStatus info={status.data} /> : null}
    </Section>
  )
}
