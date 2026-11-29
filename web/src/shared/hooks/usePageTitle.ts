import { useEffect, useSyncExternalStore } from 'react'

// The title of the page on screen, also read by the shell for the phone's top bar and the name of
// the main area. `area` is the first part of the address it was set on: a page that is still
// loading hasn't set its own yet, and the shell then ignores the one of the page before.
export type PageTitle = { title: string; area: string } | null

let current: PageTitle = null
const listeners = new Set<() => void>()

function areaOfHash(hash: string): string {
  return hash.replace(/^#\/?/, '').split(/[/?]/)[0] ?? ''
}

function publish(title: string | null) {
  const area = areaOfHash(window.location.hash)
  if (current?.title === title && current?.area === area) return
  current = title ? { title, area } : null
  for (const listener of listeners) listener()
}

function subscribe(listener: () => void) {
  listeners.add(listener)
  return () => {
    listeners.delete(listener)
  }
}

export function usePageTitle(title: string | null) {
  useEffect(() => {
    document.title = title ? `${title} · ownpanel` : 'ownpanel'
    publish(title)
  }, [title])
}

export function useCurrentPageTitle(): PageTitle {
  return useSyncExternalStore(subscribe, () => current)
}
