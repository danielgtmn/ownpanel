import { confirm } from '@ui-sdk/react/alert-dialog'
import { Button } from '@ui-sdk/react/button'
import { toast } from '@ui-sdk/react/toast'
import { useMutation, useQuery, wentThrough } from '../../shared/query/index.ts'
import { hrefFor, hrefWithQuery, navigateTo } from '../../shared/routing/index.ts'
import { Section } from '../../shared/ui/index.ts'
import { appsOffered, changeSiteKind } from './api.ts'
import { getAppData } from './appData.ts'
import { isApp } from './releases.ts'
import { kindText, tabSegments } from './sitePage.ts'
import { toAppBlocker, toAppText, toFilesText } from './siteKind.ts'
import type { SiteSource } from './source.ts'
import type { Site } from './types.ts'

type Props = {
  site: Site
  /** The linked source: null without one, undefined while it isn't known. */
  source: SiteSource | null | undefined
}

/** Shows what the site is and changes it between a website and an app. */
export function SiteKindSection({ site, source }: Props) {
  const app = isApp(site)
  const offer = useQuery({
    queryKey: ['apps-offered'],
    queryFn: () => appsOffered().catch(() => false),
    enabled: !app,
  })
  const change = useMutation({
    mutationFn: (kind: 'static' | 'app') => changeSiteKind(site.name, kind),
    meta: { errorToast: true },
  })
  const blocker = app ? null : toAppBlocker(source === undefined ? undefined : source !== null, offer.data)

  async function toApp() {
    const yes = await confirm({
      title: `Change ${site.name} to an app?`,
      description: toAppText(site, source?.branch),
      confirmLabel: 'Change to app',
      cancelLabel: 'Cancel',
    })
    if (!yes) return
    const done = await change.mutateAsync('app').catch(() => undefined)
    if (!done) return
    if (done.build) {
      toast.success(`${site.name} is an app now. Building from commit ${done.build.short_commit}.`)
      navigateTo(hrefWithQuery(tabSegments(site.name, 'builds'), { run: done.build.id }))
    } else {
      toast.warning(`${site.name} is an app now, but no build started: ${done.build_error ?? 'unknown reason'}`)
    }
  }

  async function toFiles() {
    // The app's data goes with it: say how much.
    const data = await getAppData(site.name).catch(() => null)
    const yes = await confirm({
      title: `Change ${site.name} to a website?`,
      description: toFilesText(site, data),
      confirmLabel: 'Delete app and change',
      cancelLabel: 'Cancel',
    })
    if (!yes) return
    if (await wentThrough(change.mutateAsync('static'))) {
      toast.success(`${site.name} is a website now.`)
      navigateTo(hrefFor(...tabSegments(site.name, 'versions')))
    }
  }

  return (
    <Section
      title="Kind"
      description="A website serves the files you publish. An app is a program that keeps running."
      actions={
        <Button
          disabled={blocker !== null}
          pendingAnnouncement="Changing the kind"
          onClick={app ? toFiles : toApp}
        >
          {app ? 'Change to website' : 'Change to app'}
        </Button>
      }
    >
      <p>
        <strong>{kindText(site)}</strong>
        {blocker ? <span className="muted"> · {blocker}</span> : null}
      </p>
    </Section>
  )
}
