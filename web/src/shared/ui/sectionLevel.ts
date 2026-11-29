import { createContext, useContext } from 'react'

export const Level = createContext<2 | 3>(2)
// The heading level of the section around, or null outside one.
export const Around = createContext<2 | 3 | null>(null)

// The heading of an empty or error state: one level below the section it's in, without a frame of
// its own there. `inSection` says so for a state whose section isn't a `Section`.
export function useStateHeading(inSection?: boolean): { Heading: 'h2' | 'h3' | 'h4'; framed: boolean } {
  const around = useContext(Around)
  if (around === 3) return { Heading: 'h4', framed: false }
  if (around === 2 || inSection) return { Heading: 'h3', framed: false }
  return { Heading: 'h2', framed: true }
}
