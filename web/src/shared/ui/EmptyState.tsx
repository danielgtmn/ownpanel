import type { ReactNode } from 'react'
import { useStateHeading } from './sectionLevel.ts'

type EmptyStateProps = {
  title: string
  description?: string
  action?: ReactNode
  /** Inside a section: no frame of its own, and a heading below the section's. Implied inside `Section`. */
  inSection?: boolean
}

export function EmptyState({ title, description, action, inSection }: EmptyStateProps) {
  const { Heading, framed } = useStateHeading(inSection)
  return (
    <div className="empty-state" data-in-section={framed ? undefined : ''}>
      <Heading>{title}</Heading>
      {description ? <p className="muted">{description}</p> : null}
      {action}
    </div>
  )
}
