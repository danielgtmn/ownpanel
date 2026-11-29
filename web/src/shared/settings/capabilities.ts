import { getAppAvailability, type AppAvailability } from './apps.ts'
import { getBuildAvailability, type BuildAvailability } from './builds.ts'

export const buildAvailabilityQuery = {
  queryKey: ['settings', 'builds', 'availability'],
  queryFn: ({ signal }: { signal?: AbortSignal }) => getBuildAvailability(signal),
}

export const appAvailabilityQuery = {
  queryKey: ['settings', 'apps', 'availability'],
  queryFn: ({ signal }: { signal?: AbortSignal }) => getAppAvailability(signal),
}

export const INSTALLER_URL = 'https://raw.githubusercontent.com/danielgtmn/ownpanel/main/install.sh'

// Reasons running the installer again fixes. The others need a newer system, more disk space or time.
const INSTALLER_FIXES = new Set(['off', 'install', 'runtime', 'not_configured'])

type Availability = Pick<BuildAvailability | AppAvailability, 'available' | 'reason'>

function needsInstaller(info: Availability | undefined): boolean {
  return info !== undefined && !info.available && INSTALLER_FIXES.has(info.reason ?? '')
}

/**
 * What to run on the server to set up what is missing, or null when the installer can't help
 * (or nothing is missing). Running the installer again keeps the panel's data and settings.
 */
export function installCommand(builds: Availability | undefined, apps: Availability | undefined): string | null {
  const flags: string[] = []
  if (needsInstaller(builds)) flags.push('--builds')
  if (needsInstaller(apps)) flags.push('--apps')
  if (flags.length === 0) return null
  return `curl -fsSL ${INSTALLER_URL} | sudo bash -s -- ${flags.join(' ')}`
}
