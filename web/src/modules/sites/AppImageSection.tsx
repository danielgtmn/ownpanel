import { confirm } from '@ui-sdk/react/alert-dialog'
import { Button } from '@ui-sdk/react/button'
import { DialogClose } from '@ui-sdk/react/dialog'
import { Field, FieldDescription, FieldError, FieldLabel } from '@ui-sdk/react/field'
import { Input } from '@ui-sdk/react/input'
import { toast } from '@ui-sdk/react/toast'
import { useState, type FormEvent, type ReactNode } from 'react'
import { errorMessage } from '../../shared/api/index.ts'
import { useMutation, wentThrough } from '../../shared/query/index.ts'
import { clearQuery, hrefFor, hrefWithQuery, navigateTo, useSearchParams } from '../../shared/routing/index.ts'
import { FormDialog, Section } from '../../shared/ui/index.ts'
import { setSiteImage } from './api.ts'
import { liveVersion, shortDigest, siteImage, validateImage } from './appImage.ts'
import { startBuild } from './builds.ts'
import { tabSegments } from './sitePage.ts'
import type { Site } from './types.ts'

function Fact({ label, children }: { label: string; children: ReactNode }) {
  return (
    <div className="app-fact">
      <dt>{label}</dt>
      <dd>{children}</dd>
    </div>
  )
}

function ImageForm({ site, onSaved }: { site: Site; onSaved: (image: string) => void }) {
  const [image, setImage] = useState(siteImage(site))
  const [error, setError] = useState<string | null>(null)
  const [busy, setBusy] = useState(false)
  const save = useMutation({
    mutationFn: (next: string) => setSiteImage(site.name, next),
  })

  async function submit(event: FormEvent<HTMLFormElement>) {
    event.preventDefault()
    const problem = validateImage(image)
    if (problem) {
      setError(problem)
      return
    }
    setError(null)
    setBusy(true)
    try {
      await save.mutateAsync(image.trim())
      onSaved(image.trim())
    } catch (err) {
      setError(errorMessage(err))
      setBusy(false)
    }
  }

  return (
    <form className="form" onSubmit={submit} noValidate>
      <Field name="image" invalid={error ? true : undefined}>
        <FieldLabel>Image</FieldLabel>
        <Input
          value={image}
          autoComplete="off"
          autoCapitalize="none"
          spellCheck={false}
          placeholder="nginx:1.27"
          onValueChange={(value) => {
            setImage(value)
            setError(null)
          }}
        />
        <FieldDescription>
          The name of a public image with its tag, like nginx:1.27 or ghcr.io/acme/app:1.2. Add @sha256:… to run exactly
          one version.
        </FieldDescription>
        {error ? <FieldError match>{error}</FieldError> : null}
      </Field>
      <p className="muted">
        It is fetched now and goes live once it answers; the live version keeps running until then.
      </p>
      <div className="form-actions">
        <DialogClose disabled={busy}>Cancel</DialogClose>
        <Button type="submit" data-variant="solid" disabled={busy} pendingAnnouncement="Saving">
          {busy ? 'Fetching…' : 'Fetch image'}
        </Button>
      </div>
    </form>
  )
}

/**
 * The ready-made image an app runs: shown with the digest of the live version, fetched again, changed or removed.
 * Without an image (and without a linked repository) it offers to run one.
 */
export function AppImageSection({ site }: { site: Site }) {
  const image = siteImage(site)
  const query = useSearchParams()
  const [editing, setEditing] = useState(false)
  const open = editing || query.has('image')
  const fetchAgain = useMutation({
    mutationFn: () => startBuild(site.name),
    meta: { errorToast: true },
  })
  const remove = useMutation({
    mutationFn: () => setSiteImage(site.name, ''),
    meta: { errorToast: true },
  })
  const live = liveVersion(site)
  const digest = live?.app?.from === image ? live.app.from_digest : undefined

  async function fetchImage() {
    const started = await fetchAgain.mutateAsync().catch(() => undefined)
    if (!started) return
    toast.success(`Fetching ${image} again.`)
    navigateTo(hrefWithQuery(tabSegments(site.name, 'builds'), { run: started.id }))
  }

  async function stopUsing() {
    const yes = await confirm({
      title: 'Remove the image?',
      description: 'The live version keeps running. New versions come from a repository you link to the site instead.',
      confirmLabel: 'Remove image',
      cancelLabel: 'Cancel',
    })
    if (!yes) return
    if (await wentThrough(remove.mutateAsync()))
      toast.success('The image was removed. Link a repository to build new versions.')
  }

  return (
    <Section
      title="Ready-made image"
      description={
        image
          ? 'The app runs this image as it is published. Each new build fetches it again and becomes a new version, so you can go back as usual.'
          : 'Run an app someone else publishes, as it is, instead of building it from a repository.'
      }
      actions={
        image ? (
          <>
            <Button onClick={() => void fetchImage()} pendingAnnouncement="Starting the build">
              Fetch again
            </Button>
            <Button onClick={() => setEditing(true)}>
              Change<span className="visually-hidden"> the image</span>
            </Button>
          </>
        ) : (
          <Button onClick={() => setEditing(true)}>Choose an image</Button>
        )
      }
    >
      {image ? (
        <>
          <dl className="app-facts">
            <Fact label="Image">
              <code>{image}</code>
            </Fact>
            <Fact label="Live version">
              {digest ? (
                <code title={digest}>{shortDigest(digest)}</code>
              ) : (
                <span className="muted">Not fetched yet</span>
              )}
            </Fact>
          </dl>
          <div className="form-actions">
            <Button onClick={() => void stopUsing()}>Remove image</Button>
          </div>
        </>
      ) : null}
      <FormDialog
        open={open}
        onOpenChange={(next) => {
          setEditing(next)
          if (!next && query.has('image')) clearQuery()
        }}
        title={image ? 'Change image' : 'Choose an image'}
        description={`The ready-made image ${site.name} runs.`}
      >
        <ImageForm
          site={site}
          onSaved={(next) => {
            setEditing(false)
            if (query.has('image')) clearQuery()
            toast.success(`Fetching ${next}. It goes live once it answers.`)
            navigateTo(hrefFor(...tabSegments(site.name, 'builds')))
          }}
        />
      </FormDialog>
    </Section>
  )
}
