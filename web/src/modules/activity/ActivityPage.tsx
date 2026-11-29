import { Button } from '@ui-sdk/react/button'
import { useState } from 'react'
import { errorMessage } from '../../shared/api/index.ts'
import { formatDateTime, isoTimestamp } from '../../shared/format/index.ts'
import { usePageTitle } from '../../shared/hooks/index.ts'
import { keepPreviousData, useQuery } from '../../shared/query/index.ts'
import { EmptyState, ErrorState, LoadingState, PageHeader } from '../../shared/ui/index.ts'
import { listActivity } from './api.ts'
import { describeActivity, describeDetail, LIMITS, nextLimit } from './sentences.ts'
import type { Activity } from './types.ts'

function ActivityRow({ entry }: { entry: Activity }) {
  return (
    <li className="record-row activity-row">
      <div className="record-main">
        <p className="activity-sentence">{describeActivity(entry)}</p>
        {describeDetail(entry) ? <p className="muted activity-detail">{describeDetail(entry)}</p> : null}
      </div>
      <time className="muted activity-time" dateTime={isoTimestamp(entry.at)}>
        {formatDateTime(entry.at)}
      </time>
    </li>
  )
}

export function ActivityPage() {
  const [limit, setLimit] = useState<number>(LIMITS[0])
  // The entries shown so far stay while more of them load.
  const entries = useQuery({
    queryKey: ['activity', limit],
    queryFn: () => listActivity(limit),
    placeholderData: keepPreviousData,
  })
  usePageTitle('Activity')

  const shown = entries.data
  const loadingMore = entries.isPlaceholderData
  const more = nextLimit(limit)

  return (
    <>
      <PageHeader title="Activity" description="What people did in this panel, newest first." />
      {entries.status === 'pending' ? <LoadingState label="Loading activity…" /> : null}
      {entries.status === 'error' ? (
        <ErrorState title="Couldn't load the activity" message={errorMessage(entries.error)} onRetry={() => entries.refetch()} />
      ) : null}
      {entries.status !== 'error' && shown && shown.length === 0 ? (
        <EmptyState title="Nothing yet" description="Changes people make in the panel show up here." />
      ) : null}
      {entries.status !== 'error' && shown && shown.length > 0 ? (
        <>
          <ul className="record-list" aria-label="Activity">
            {shown.map((entry) => (
              <ActivityRow key={entry.id} entry={entry} />
            ))}
          </ul>
          <div className="activity-more">
            {more !== null && shown.length >= limit ? (
              <Button disabled={loadingMore} onClick={() => setLimit(more)}>
                {loadingMore ? 'Loading…' : 'Show more'}
              </Button>
            ) : null}
            {more === null && shown.length >= limit ? (
              <p className="muted">Showing the latest {limit} entries.</p>
            ) : null}
          </div>
        </>
      ) : null}
    </>
  )
}
