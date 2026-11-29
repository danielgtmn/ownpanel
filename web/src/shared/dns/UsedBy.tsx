import './usedBy.css'
import { Fragment } from 'react'
import { useSession } from '../session/index.ts'
import { parseUse, type DomainUse } from './uses.ts'

function UseLink({ use, withDetail }: { use: DomainUse; withDetail: boolean }) {
  const { isAdmin } = useSession()
  // Only administrators can open the panel's own settings.
  const href = use.kind === 'panel' && !isAdmin ? undefined : use.href
  return (
    <>
      {href ? <a href={href}>{use.label}</a> : <span>{use.label}</span>}
      {withDetail && use.detail ? <span className="muted"> ({use.detail})</span> : null}
    </>
  )
}

type Props = {
  // What uses a domain, as the server describes it (used_by, or the names in a delete error).
  uses: string[]
  // inline: one line of links for a list row; list: one use per line with the names it uses.
  variant?: 'inline' | 'list'
  label?: string
}

export function UsedBy({ uses, variant = 'list', label }: Props) {
  const parsed = uses.map(parseUse)
  if (variant === 'inline') {
    return (
      <span className="used-by-inline">
        {parsed.map((use, index) => (
          <Fragment key={uses[index]}>
            {index > 0 ? ', ' : null}
            <UseLink use={use} withDetail={false} />
          </Fragment>
        ))}
      </span>
    )
  }
  return (
    <ul className="used-by-list" aria-label={label}>
      {parsed.map((use, index) => (
        <li key={uses[index]}>
          <UseLink use={use} withDetail />
        </li>
      ))}
    </ul>
  )
}
