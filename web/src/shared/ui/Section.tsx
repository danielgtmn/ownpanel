import { useContext, useId, type ReactNode } from 'react'
import { Around, Level } from './sectionLevel.ts'

type SectionProps = {
  // Lets a button scroll to the section (scrollToSection).
  id?: string
  title: string
  description?: ReactNode
  actions?: ReactNode
  tone?: 'default' | 'danger'
  children: ReactNode
}

// Sections inside a group with its own heading (like the groups of the mailbox page) get the next heading level.
export function SectionLevel({ level, children }: { level: 2 | 3; children: ReactNode }) {
  return <Level.Provider value={level}>{children}</Level.Provider>
}

export function Section({ id, title, description, actions, tone = 'default', children }: SectionProps) {
  const titleId = useId()
  const level = useContext(Level)
  const Heading = level === 3 ? 'h3' : 'h2'
  return (
    <section id={id} className="section" data-tone={tone} aria-labelledby={titleId}>
      <div className="section-head">
        <div>
          <Heading id={titleId}>{title}</Heading>
          {description ? <p className="muted">{description}</p> : null}
        </div>
        {actions ? <div className="section-actions">{actions}</div> : null}
      </div>
      <div className="section-body">
        <Around.Provider value={level}>{children}</Around.Provider>
      </div>
    </section>
  )
}
