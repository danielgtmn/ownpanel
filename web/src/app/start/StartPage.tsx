import { Button } from '@ui-sdk/react/button'
import { dnsConnectionsKey, listConnections, ownConnections } from '../../shared/dns/index.ts'
import { overviewSummary, type FamilyRow } from '../../shared/families/index.ts'
import { usePageTitle } from '../../shared/hooks/index.ts'
import { useQuery } from '../../shared/query/index.ts'
import { useSession } from '../../shared/session/index.ts'
import { ErrorState, LoadingState, PageHeader, Section, StatusBadge } from '../../shared/ui/index.ts'
import { familyHref } from '../sidebar/selection.ts'
import type { DomainData } from '../sidebar/useDomainData.ts'
import { checklist, checklistDone, checklistProgress, problems, type ChecklistItem } from './start.ts'
import './start.css'

function Check({ done }: { done: boolean }) {
  return (
    <span className="checklist-mark" data-done={done ? '' : undefined} aria-hidden="true">
      {done ? (
        <svg width="12" height="12" viewBox="0 0 24 24" fill="none" stroke="currentColor" strokeWidth="3">
          <path d="M5 12.5l4.5 4.5L19 7.5" strokeLinecap="round" strokeLinejoin="round" />
        </svg>
      ) : null}
    </span>
  )
}

function Checklist({ items }: { items: ChecklistItem[] }) {
  return (
    <Section title="Getting started" description={checklistProgress(items)}>
      <ol className="checklist" aria-label="Getting started">
        {items.map((item) => (
          <li key={item.id} className="checklist-item" data-done={item.done ? '' : undefined}>
            <Check done={item.done} />
            {item.done ? (
              <span>
                {item.label}
                <span className="visually-hidden"> (done)</span>
              </span>
            ) : (
              <a href={item.href}>{item.label}</a>
            )}
          </li>
        ))}
      </ol>
    </Section>
  )
}

function Counts({ rows }: { rows: FamilyRow[] }) {
  return (
    <ul className="start-counts" aria-label="What is in the panel">
      {rows.map((row) => {
        const Icon = row.icon
        return (
          <li key={row.key}>
            <a className="start-count" href={row.href}>
              <span className="start-count-label">
                <Icon />
                {row.label}
              </span>
              <span className="start-count-value">{row.detail ?? '–'}</span>
            </a>
          </li>
        )
      })}
    </ul>
  )
}

export function StartPage({ data, rows }: { data: DomainData; rows: FamilyRow[] }) {
  const { user } = useSession()
  const connections = useQuery({ queryKey: dnsConnectionsKey, queryFn: listConnections })
  usePageTitle('Overview')

  if (data.status === 'loading') return <LoadingState label="Loading your domains…" />
  if (data.status === 'error') {
    return <ErrorState title="Couldn't load your domains" message="Check your connection and try again." onRetry={data.retry} />
  }

  const accounts = connections.data ? ownConnections(connections.data, user).length : null
  const items = checklist({ sources: data.sources, families: data.families, dnsAccounts: accounts })
  // The list ticks off what already exists, so it waits for the accounts rather than showing a step as open.
  const showChecklist = connections.status !== 'pending' && !checklistDone(items)
  const next = showChecklist ? items.find((item) => !item.done) : undefined
  const found = problems(data.families, data.states)

  return (
    <>
      <PageHeader
        title="Overview"
        description={overviewSummary(data.sources, data.families)}
        actions={
          next ? (
            <Button data-variant="solid" render={<a href={next.href} />}>
              {next.label}
            </Button>
          ) : null
        }
      />
      <Counts rows={rows} />
      {showChecklist ? <Checklist items={items} /> : null}
      <Section title="Needs attention">
        {found.length === 0 ? (
          data.families.length === 0 ? (
            <p className="muted">Nothing runs here yet.</p>
          ) : (
            <StatusBadge tone="positive">Everything works</StatusBadge>
          )
        ) : (
          <ul className="record-list" aria-label="Domains that need attention">
            {found.map((problem) => (
              <li key={problem.domain} className="record-row start-problem">
                <a href={familyHref(problem.domain)}>{problem.domain}</a>
                <span className="muted">{problem.text}</span>
              </li>
            ))}
          </ul>
        )}
      </Section>
    </>
  )
}
