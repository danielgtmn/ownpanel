import { Button } from '@ui-sdk/react/button'
import { errorMessage } from '../../shared/api/index.ts'
import { useQuery } from '../../shared/query/index.ts'
import { LoadingState, Section, StatusBadge } from '../../shared/ui/index.ts'
import { hrefFor } from '../../shared/routing/index.ts'
import {
  appAvailabilityQuery,
  appStateLabel,
  AppsStatus,
  appUsageText,
  listApps,
  mainVersion,
  type AppOverview,
} from '../../shared/settings/index.ts'

const TITLE = 'Running apps'
const DESCRIPTION = 'Whether this server can run sites that come with a program of their own.'

/** Every app on the server and what it uses; nothing while there is none. */
export function AppsList({ list }: { list: AppOverview[] }) {
  if (list.length === 0) return null
  return (
    <ul className="record-list" aria-label="Apps on this server">
      {list.map((app) => {
        const v = mainVersion(app)
        const state = v ? appStateLabel(v) : null
        const usage = v ? appUsageText(v) : ''
        const others = app.versions.length - 1
        return (
          <li key={app.site} className="record-row">
            <div className="record-main">
              <h3 className="record-title">
                {app.known ? <a href={hrefFor('sites', app.site)}>{app.site}</a> : app.site}
              </h3>
              <ul className="record-facts">
                {app.owner ? <li>Belongs to {app.owner}</li> : null}
                {app.known ? null : <li>Being removed</li>}
                {v && v.restarts > 0 ? (
                  <li>
                    Started again {v.restarts} {v.restarts === 1 ? 'time' : 'times'}
                  </li>
                ) : null}
                {others > 0 ? (
                  <li>
                    {others} more {others === 1 ? 'version' : 'versions'} on the server
                  </li>
                ) : null}
              </ul>
              {usage ? <p className="muted">{usage}</p> : null}
            </div>
            {state ? <StatusBadge tone={state.tone}>{state.label}</StatusBadge> : null}
          </li>
        )
      })}
    </ul>
  )
}

export function AppsSection() {
  const status = useQuery(appAvailabilityQuery)
  const list = useQuery({ queryKey: ['settings', 'apps', 'list'], queryFn: ({ signal }) => listApps(signal) })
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
      {status.status === 'success' ? <AppsStatus info={status.data} /> : null}
      {list.status === 'success' ? <AppsList list={list.data} /> : null}
    </Section>
  )
}
