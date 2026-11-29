import { confirm } from '@ui-sdk/react/alert-dialog'
import { Button } from '@ui-sdk/react/button'
import { toast } from '@ui-sdk/react/toast'
import { useEffect, useState } from 'react'
import { errorMessage } from '../../shared/api/index.ts'
import { formatDate, isoTimestamp } from '../../shared/format/index.ts'
import { useMutation, useQuery, wentThrough } from '../../shared/query/index.ts'
import { clearQuery, useSearchParams } from '../../shared/routing/index.ts'
import { useSession } from '../../shared/session/index.ts'
import { ErrorState, ExternalIcon, LoadingState, Section } from '../../shared/ui/index.ts'
import { GitSourceDetails, NotifySecretDialog, type ShownSecret } from './GitSourceDetails.tsx'
import { PreviewsDialog } from './PreviewsDialog.tsx'
import {
  getSiteSource,
  previewsSummary,
  removeSiteSource,
  sourceProblem,
  type SiteSource,
  type SiteSourceState,
} from './source.ts'
import { SourceDialog } from './SourceDialog.tsx'

const description = "Where this site's code comes from."

type RowProps = {
  site: string
  source: SiteSource
  publishingAvailable: boolean
  onSecret: (secret: ShownSecret) => void
}

function SourceRow({ site, source, publishingAvailable, onSecret }: RowProps) {
  const problem = sourceProblem(source)
  return (
    <ul className="record-list" aria-label="Source">
      <li className="record-row">
        <div className="record-main">
          <h3 className="record-title">
            {source.url ? (
              <a className="inline-link" href={source.url} target="_blank" rel="noreferrer noopener">
                {source.repository}
                <ExternalIcon />
              </a>
            ) : (
              source.repository
            )}
          </h3>
          <ul className="record-facts">
            {source.kind === 'git' && source.server ? <li>On {source.server}</li> : null}
            <li>
              Branch <span className="source-branch">{source.branch}</span>
            </li>
            {source.folder ? (
              <li>
                Folder <span className="source-branch">{source.folder}</span>
              </li>
            ) : null}
            <li>{source.publish_on_push ? 'Publish on push: on' : 'Publish on push: off'}</li>
            {source.kind === 'github' ? <li>{previewsSummary(source)}</li> : null}
            <li>
              Linked <time dateTime={isoTimestamp(source.linked_at)}>{formatDate(source.linked_at)}</time>
              {source.linked_by ? ` by ${source.linked_by}` : ''}
            </li>
          </ul>
          {problem ? (
            <p className="source-problem" role="status">
              {problem}
            </p>
          ) : null}
          {source.kind === 'git' ? <GitSourceDetails site={site} source={source} onSecret={onSecret} /> : null}
          {source.publish_on_push && !publishingAvailable ? (
            <p className="notice">
              Publishing on push starts once building on the server is available. Until then, publish files as before.
            </p>
          ) : null}
        </div>
      </li>
    </ul>
  )
}

export function SourceSection({ site, app = false }: { site: string; app?: boolean }) {
  const { isAdmin } = useSession()
  const state = useQuery({ queryKey: ['sites', site, 'source'], queryFn: () => getSiteSource(site) })
  const [editing, setEditing] = useState(false)
  // "Link the source" on the overview opens the dialog here once (?link).
  const wantsLink = useSearchParams().has('link')
  const [linkAsked, setLinkAsked] = useState(false)
  if (wantsLink && !linkAsked && state.status === 'success') {
    setLinkAsked(true)
    setEditing(true)
  }
  // Ready for the next ?link once the address dropped it (the section stays mounted on its tab).
  if (!wantsLink && linkAsked) setLinkAsked(false)
  useEffect(() => {
    if (linkAsked) clearQuery()
  }, [linkAsked])
  // A notification secret just made: shown once, dropped when its dialog closes.
  const [secret, setSecret] = useState<ShownSecret | null>(null)
  const [previews, setPreviews] = useState(false)
  const unlinkSource = useMutation({ mutationFn: () => removeSiteSource(site), meta: { errorToast: true } })

  function previewsSaved() {
    setPreviews(false)
    toast.success(`Saved which pull requests are built as versions of ${site}.`)
  }

  function linked(next: SiteSourceState) {
    setEditing(false)
    if (next.source) toast.success(`${site} is linked to ${next.source.repository}, branch ${next.source.branch}.`)
    if (next.source && next.notify_secret) {
      setSecret({ secret: next.notify_secret, url: next.source.notify_url ?? '', server: next.source.server })
    }
  }

  async function unlink(source: SiteSource) {
    const yes = await confirm({
      title: `Unlink ${site} from ${source.repository}?`,
      description: 'The site and its published files stay as they are. Pushes to the repository no longer concern it.',
      confirmLabel: 'Unlink repository',
      cancelLabel: 'Cancel',
    })
    if (!yes) return
    if (await wentThrough(unlinkSource.mutateAsync())) toast.success(`${site} is no longer linked to ${source.repository}.`)
  }

  if (state.status === 'pending') {
    return (
      <Section title="Source" description={description}>
        <LoadingState label="Loading the source…" />
      </Section>
    )
  }
  if (state.status === 'error') {
    return (
      <Section title="Source" description={description}>
        <ErrorState title="Couldn't load the source" message={errorMessage(state.error)} onRetry={() => state.refetch()} />
      </Section>
    )
  }
  const { source, publishing_available: publishingAvailable } = state.data
  const actions = (
    <>
      <Button data-variant={source ? undefined : 'solid'} onClick={() => setEditing(true)}>
        {source ? (
          <>
            Change<span className="visually-hidden"> the source</span>
          </>
        ) : (
          'Link a repository'
        )}
      </Button>
      {source?.kind === 'github' ? (
        <Button onClick={() => setPreviews(true)}>
          Pull requests<span className="visually-hidden">: choose which are built</span>
        </Button>
      ) : null}
      {source ? (
        <Button pendingAnnouncement="Unlinking" onClick={() => unlink(source)}>
          Unlink<span className="visually-hidden"> the repository</span>
        </Button>
      ) : null}
    </>
  )

  return (
    <Section title="Source" description={description} actions={actions}>
      {source ? (
        <SourceRow
          site={site}
          source={source}
          publishingAvailable={publishingAvailable}
          onSecret={setSecret}
        />
      ) : (
        <p className="muted">
          {app
            ? 'Not linked yet. Link the repository your app comes from; every push to its branch builds a new version.'
            : 'Not linked to a repository. Link one to publish the site from a branch instead of uploading files.'}
        </p>
      )}
      {source?.kind === 'github' ? (
        <PreviewsDialog
          open={previews}
          onOpenChange={setPreviews}
          site={site}
          source={source}
          onSaved={previewsSaved}
        />
      ) : null}
      <SourceDialog
        open={editing}
        onOpenChange={setEditing}
        site={site}
        current={source}
        publishingAvailable={publishingAvailable}
        onLinked={linked}
        canUseGitHub={isAdmin}
      />
      <NotifySecretDialog shown={secret} onClose={() => setSecret(null)} />
    </Section>
  )
}
