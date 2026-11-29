import { Button } from '@ui-sdk/react/button'
import { errorMessage } from '../../shared/api/index.ts'
import { useQuery } from '../../shared/query/index.ts'
import { buildAvailabilityQuery, BuildsStatus } from '../../shared/settings/index.ts'
import { LoadingState, Section } from '../../shared/ui/index.ts'

const TITLE = 'Building sites'
const DESCRIPTION = 'Whether this server can build sites from their source itself.'

export function BuildsSection() {
  const status = useQuery(buildAvailabilityQuery)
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
