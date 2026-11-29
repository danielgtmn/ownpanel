import './usedBy.css'
import { Fragment } from 'react'
import { useSession } from '../session/index.ts'
import { keyOf, linkFor, type DomainUse } from './uses.ts'

function UseLink({ use, withDetail }: { use: DomainUse; withDetail: boolean }) {
  const { isAdmin } = useSession()
  const link = linkFor(use)
  // Only administrators can open the panel's own settings.
  const href = use.kind === 'panel' && !isAdmin ? undefined : link.href
  return (
    <>
      {href ? <a href={href}>{link.label}</a> : <span>{link.label}</span>}
      {withDetail && link.detail ? <span className="muted"> ({link.detail})</span> : null}
    </>
  )
}

type Props = {
  // What uses a domain, as the server lists it (`uses` of zones and domains, or of a refused delete).
  uses: DomainUse[]
  // inline: one line of links for a list row; list: one use per line with the names it uses.
  variant?: 'inline' | 'list'
  label?: string
}

export function UsedBy({ uses, variant = 'list', label }: Props) {
  if (variant === 'inline') {
    return (
      <span className="used-by-inline">
        {uses.map((use, index) => (
          <Fragment key={keyOf(use)}>
            {index > 0 ? ', ' : null}
            <UseLink use={use} withDetail={false} />
          </Fragment>
        ))}
      </span>
    )
  }
  return (
    <ul className="used-by-list" aria-label={label}>
      {uses.map((use) => (
        <li key={keyOf(use)}>
          <UseLink use={use} withDetail />
        </li>
      ))}
    </ul>
  )
}
