import type { Site, Version } from './types.ts'

/*
 * Ready-made images as the source of an app. The server checks a name the
 * way it checks the images a build starts from; the check here only catches
 * what is plainly wrong before sending, the server's answer is what counts.
 */

/** The ready-made image the site runs, '' when it is built from a repository. */
export function siteImage(site: Site): string {
  return site.kind === 'app' ? (site.app?.image ?? '') : ''
}

const imageNameRe =
  /^(?:[a-z0-9](?:[a-z0-9-]*[a-z0-9])?(?:\.[a-z0-9](?:[a-z0-9-]*[a-z0-9])?)*(?::[0-9]{1,5})?\/)?[a-z0-9]+(?:(?:[._]|__|-+)[a-z0-9]+)*(?:\/[a-z0-9]+(?:(?:[._]|__|-+)[a-z0-9]+)*)*(?::[A-Za-z0-9_][A-Za-z0-9_.-]{0,127})?(?:@sha256:[0-9a-f]{64})?$/

/** An error for people, or null when the name may be an image the server accepts. */
export function validateImage(value: string): string | null {
  const name = value.trim()
  if (name === '') return 'Enter the name of the image, like nginx:1.27.'
  if (name.length > 512) return 'The name is longer than 512 characters.'
  if (name.includes('$')) return 'Enter the name itself, without a placeholder.'
  if (/^[a-z-]+:\//.test(name) || name.startsWith('containers-storage:')) {
    return 'Enter the name of an image in a public registry, not a file on the server.'
  }
  if (!imageNameRe.test(name) || name === 'scratch') {
    return 'Enter an image name like nginx:1.27 or ghcr.io/acme/app:1.2. Lowercase letters, with an optional tag.'
  }
  const first = name.split('/')[0]
  if (
    name.includes('/') &&
    (first === 'localhost' || first.startsWith('localhost:') || /^[0-9.]+(:[0-9]+)?$/.test(first))
  ) {
    return 'Enter an image in a registry on the Internet, not on this server or an address.'
  }
  return null
}

/** The first characters of a digest, as people compare them: "sha256:1a2b3c4d5e6f". */
export function shortDigest(digest: string): string {
  return digest.startsWith('sha256:') ? digest.slice(0, 'sha256:'.length + 12) : digest
}

/** The live version, if any. */
export function liveVersion(site: Site): Version | undefined {
  return site.versions?.find((version) => version.live)
}

/** The image a digest pins, to run exactly that version again: "nginx@sha256:…". */
export function pinnedImage(image: string, digest: string): string {
  const name = image.split('@')[0]
  return `${name}@${digest}`
}
