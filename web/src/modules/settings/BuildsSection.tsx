import { Button } from '@ui-sdk/react/button'
import { errorMessage } from '../../shared/api/index.ts'
import { useQuery } from '../../shared/query/index.ts'
import { LoadingState, Section, StatusBadge } from '../../shared/ui/index.ts'
import { activityText, buildSummary, getBuildAvailability, type BuildAvailability } from './builds.ts'

const TITLE = 'Building sites'
const DESCRIPTION = 'Whether this server can build sites from their source itself.'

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

export function BuildsSection() {
  const status = useQuery({ queryKey: ['settings', 'builds', 'availability'], queryFn: ({ signal }) => getBuildAvailability(signal) })
  return (
    <Section title={TITLE} description={DESCRIPTION}>
      {status.status === 'pending' ? <LoadingState label="Checking…" /> : null}
      {status.status === 'error' ? (
        <div className="notice update-check-failed">
          <span>{errorMessage(status.error)}</span>
          <Button pendingAnnouncement="Loading" onClick={() => status.refetch()}>
            Try again
          </Button>
        </div>
      ) : null}
      {status.status === 'success' ? <BuildsStatus info={status.data} /> : null}
    </Section>
  )
}
