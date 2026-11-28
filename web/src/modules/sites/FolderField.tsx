import { Field, FieldDescription, FieldError, FieldLabel } from '@ui-sdk/react/field'
import { Input } from '@ui-sdk/react/input'

/**
 * The folder of the site in its repository, for sites that are one part of
 * a larger repository (an app in a monorepo). Optional: empty is the whole
 * repository.
 */
export function FolderField({
  value,
  onChange,
  error,
  checkedLater,
}: {
  value: string
  onChange: (folder: string) => void
  error?: string
  /** The panel cannot look into the repository yet, so the folder is checked later. */
  checkedLater?: boolean
}) {
  return (
    <Field name="folder" invalid={error ? true : undefined}>
      <FieldLabel>Folder (optional)</FieldLabel>
      <Input
        value={value}
        onChange={(event) => onChange(event.currentTarget.value)}
        placeholder="apps/web"
        spellCheck={false}
        autoComplete="off"
        autoCapitalize="off"
      />
      <FieldDescription>
        Leave empty when the repository is just this site. If the site is one of several in the repository, enter its
        folder: the whole repository is installed for the build, and the site’s output folder is found inside this one.
        {checkedLater ? ' Whether the folder exists shows once the panel can read the repository.' : ''}
      </FieldDescription>
      {error ? <FieldError match>{error}</FieldError> : null}
    </Field>
  )
}
