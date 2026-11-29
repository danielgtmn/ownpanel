import { Button } from '@ui-sdk/react/button'
import { toast } from '@ui-sdk/react/toast'
import { useState } from 'react'
import { errorMessage } from '../../shared/api/index.ts'
import { useQuery } from '../../shared/query/index.ts'
import { ErrorState, LoadingState, Section } from '../../shared/ui/index.ts'
import { getBuildSettings, settingsSummary } from './builds.ts'
import { BuildSettingsDialog } from './BuildSettingsDialog.tsx'

const title = 'Build'
const description = 'How the files of the repository become the site.'

/** The build settings of a site of files with a repository. */
export function BuildSettingsSection({ site }: { site: string }) {
  const settings = useQuery({ queryKey: ['sites', site, 'build-settings'], queryFn: () => getBuildSettings(site) })
  const [editing, setEditing] = useState(false)

  if (settings.status === 'pending') {
    return (
      <Section title={title} description={description}>
        <LoadingState label="Loading the build settings…" />
      </Section>
    )
  }
  if (settings.status === 'error') {
    return (
      <Section title={title} description={description}>
        <ErrorState
          title="Couldn't load the build settings"
          message={errorMessage(settings.error)}
          onRetry={() => settings.refetch()}
        />
      </Section>
    )
  }
  const data = settings.data
  if (!data.builds_available) {
    return (
      <Section title={title} description={description}>
        <p className="muted">This server doesn't build sites. Upload the finished files instead.</p>
      </Section>
    )
  }
  return (
    <Section
      title={title}
      description={description}
      actions={
        <Button data-variant={data.configured ? undefined : 'solid'} onClick={() => setEditing(true)}>
          {data.configured ? (
            <>
              Change<span className="visually-hidden"> the build settings</span>
            </>
          ) : (
            'Set up the build'
          )}
        </Button>
      }
    >
      <p className="build-summary">{settingsSummary(data)}</p>
      <BuildSettingsDialog
        open={editing}
        onOpenChange={setEditing}
        site={site}
        settings={data}
        onSaved={() => {
          setEditing(false)
          toast.success(`The build settings of ${site} are saved.`)
        }}
      />
    </Section>
  )
}
