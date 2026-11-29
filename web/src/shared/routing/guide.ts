// The guides (the project's wiki), for what the panel can't do by itself, like restoring a whole server.
const GUIDE = 'https://github.com/danielgtmn/ownpanel/wiki'

export function guideHref(page: string, section?: string): string {
  return `${GUIDE}/${page}${section ? `#${section}` : ''}`
}
