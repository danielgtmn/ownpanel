import { getSettings } from './api.ts'

// Query keys of the panel's settings, shared by every page that loads them. A key always goes with the
// loader named next to it, so the settings page and the setup share the cached answer.

/** `getSettings()`: the panel's settings. Keys of other settings data start with it too. */
export const settingsKey = ['settings'] as const

export const settingsQuery = { queryKey: settingsKey, queryFn: getSettings }
