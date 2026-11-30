import { Button } from '@ui-sdk/react/button'
import { errorMessage } from '../../shared/api/index.ts'
import { useQuery } from '../../shared/query/index.ts'
import {
  appAvailabilityQuery,
  AppsStatus,
  buildAvailabilityQuery,
  BuildsStatus,
  installCommand,
  ServerCommand,
} from '../../shared/settings/index.ts'
import { LoadingState } from '../../shared/ui/index.ts'

export function ServerStep() {
  const builds = useQuery(buildAvailabilityQuery)
  const apps = useQuery(appAvailabilityQuery)
  const command = installCommand(builds.data, apps.data)
  return (
    <>
      <ul className="capability-list" aria-label="What this server can do">
        {[
          { key: 'builds', query: builds, render: () => (builds.data ? <BuildsStatus info={builds.data} /> : null) },
          { key: 'apps', query: apps, render: () => (apps.data ? <AppsStatus info={apps.data} /> : null) },
        ].map(({ key, query, render }) => (
          <li key={key} className="capability">
            {query.status === 'pending' ? <LoadingState label="Checking…" /> : null}
            {query.status === 'error' ? (
              <div className="notice capability-failed">
                <span>{errorMessage(query.error)}</span>
                <Button pendingAnnouncement="Loading" onClick={() => query.refetch()}>
                  Try again
                </Button>
              </div>
            ) : null}
            {query.status === 'success' ? render() : null}
          </li>
        ))}
      </ul>
      {command ? (
        <div className="wizard-fields wizard-wide">
          <p>The panel can't set this up itself. Run this on the server; your sites and settings stay as they are:</p>
          <ServerCommand command={command} label="Command that sets up what is missing" />
        </div>
      ) : null}
    </>
  )
}
