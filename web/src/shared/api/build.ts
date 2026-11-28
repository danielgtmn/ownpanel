// The panel names its web app in a header on every answer (the build changes with every update). A page that
// sees a different one than it started with is outdated, so it loads itself again: otherwise people keep the old
// interface, or see a sign-in screen the new version has no reason to show.
export const BUILD_HEADER = 'X-Ownpanel-Build'

// Remembers the change of build the page last reloaded for ("old>new"), so a panel that keeps switching between
// two builds can't make it loop.
const RELOADED_KEY = 'ownpanel.reloadedFor'

type Storage = Pick<globalThis.Storage, 'getItem' | 'setItem'>

export type BuildWatchEnv = {
  reload: () => void
  storage: () => Storage | null
}

const browser: BuildWatchEnv = {
  reload: () => window.location.reload(),
  storage: () => window.sessionStorage,
}

export type BuildWatch = {
  // Told the build of every answer. True when the page is outdated and is going to reload: now, or as soon as
  // nothing holds it back.
  notice: (build: string | null) => boolean
  // Reloads if the page is outdated and nothing holds it back. True when the page is reloading.
  reloadIfDue: () => boolean
  // Holds a reload back (while something on screen must not be lost) until the returned function is called.
  hold: () => () => void
}

export function createBuildWatch(env: BuildWatchEnv = browser): BuildWatch {
  let loaded: string | null = null
  // The change of build a reload is due for, if any.
  let due: string | null = null
  let reloading = false
  let holds = 0

  function notice(build: string | null): boolean {
    if (reloading || due !== null) return true
    if (!build) return false
    if (loaded === null) loaded = build
    if (build === loaded) return false
    const change = `${loaded}>${build}`
    try {
      const storage = env.storage()
      // Without storage a reload couldn't be told from a loop; keep the page as it is.
      if (!storage || storage.getItem(RELOADED_KEY) === change) return false
    } catch {
      return false
    }
    due = change
    return true
  }

  function reloadIfDue(): boolean {
    if (reloading) return true
    if (due === null || holds > 0) return false
    try {
      const storage = env.storage()
      if (!storage) throw new Error('no storage')
      storage.setItem(RELOADED_KEY, due)
    } catch {
      // It can't be remembered, so it could loop: keep the page as it is.
      loaded = due.slice(due.indexOf('>') + 1)
      due = null
      return false
    }
    reloading = true
    env.reload()
    return true
  }

  function hold(): () => void {
    holds++
    let released = false
    return () => {
      if (released) return
      released = true
      holds--
    }
  }

  return { notice, reloadIfDue, hold }
}
