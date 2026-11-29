import { confirm } from '@ui-sdk/react/alert-dialog'
import { Button } from '@ui-sdk/react/button'
import { toast } from '@ui-sdk/react/toast'
import { useState } from 'react'
import { errorMessage } from '../../shared/api/index.ts'
import { formatDate, isoTimestamp } from '../../shared/format/index.ts'
import { usePageTitle } from '../../shared/hooks/index.ts'
import { useMutation, useQuery, wentThrough } from '../../shared/query/index.ts'
import { loadSession, ROLE_LABEL, useSession, type Role, type User } from '../../shared/session/index.ts'
import { ErrorState, LoadingState, PageHeader } from '../../shared/ui/index.ts'
import { createUser, deleteUser, listUsers, resetTwoFactor, updateUser } from './api.ts'
import { AddPersonDialog } from './AddPersonDialog.tsx'
import { NewPasswordDialog } from './NewPasswordDialog.tsx'
import { PersonEmailDialog } from './PersonEmailDialog.tsx'
import { isSelf, otherRole, roleChangeQuestion } from './rules.ts'

type PersonRowProps = {
  person: User
  self: boolean
  onChangeRole: (person: User) => Promise<void>
  onNewPassword: (person: User) => void
  onEmail: (person: User) => void
  onResetTwoFactor: (person: User) => Promise<void>
  onRemove: (person: User) => Promise<void>
}

function PersonRow({ person, self, onChangeRole, onNewPassword, onEmail, onResetTwoFactor, onRemove }: PersonRowProps) {
  return (
    <li className="record-row">
      <div className="record-main">
        <h2 className="record-title">
          {person.name}
          {self ? <span className="muted"> (you)</span> : null}
        </h2>
        <ul className="record-facts">
          <li>{ROLE_LABEL[person.role]}</li>
          <li>{person.email ? <span className="record-email">{person.email}</span> : <span className="muted">No e-mail address</span>}</li>
          {person.two_factor ? <li>Two-factor sign-in on</li> : null}
          <li>
            Since <time dateTime={isoTimestamp(person.created_at)}>{formatDate(person.created_at)}</time>
          </li>
        </ul>
        {self ? (
          <p className="muted record-note">Another administrator can change your role or remove you.</p>
        ) : null}
      </div>
      <div className="record-actions">
        {self ? null : (
          <Button pendingAnnouncement="Saving" onClick={() => onChangeRole(person)}>
            {person.role === 'admin' ? 'Make member' : 'Make administrator'}
            <span className="visually-hidden"> ({person.name})</span>
          </Button>
        )}
        <Button onClick={() => onEmail(person)}>
          {person.email ? 'Change e-mail address' : 'Add e-mail address'}
          <span className="visually-hidden"> ({person.name})</span>
        </Button>
        <Button onClick={() => onNewPassword(person)}>
          Set new password<span className="visually-hidden"> ({person.name})</span>
        </Button>
        {person.two_factor && !self ? (
          <Button pendingAnnouncement="Turning off" onClick={() => onResetTwoFactor(person)}>
            Turn off two-factor sign-in<span className="visually-hidden"> ({person.name})</span>
          </Button>
        ) : null}
        {self ? null : (
          <Button data-variant="destructive" pendingAnnouncement="Removing" onClick={() => onRemove(person)}>
            Remove<span className="visually-hidden"> {person.name}</span>
          </Button>
        )}
      </div>
    </li>
  )
}

export function UsersPage() {
  const { user: me } = useSession()
  const people = useQuery({ queryKey: ['users'], queryFn: listUsers })
  const [adding, setAdding] = useState(false)
  const [passwordFor, setPasswordFor] = useState<User | null>(null)
  const [emailFor, setEmailFor] = useState<User | null>(null)
  const addPerson = useMutation({ mutationFn: createUser })
  const changePerson = useMutation({
    mutationFn: ({ id, changes }: { id: string; changes: Parameters<typeof updateUser>[1] }) => updateUser(id, changes),
  })
  // The role changes from a confirmation, not a form, so its failure is a toast.
  const changeRoleOf = useMutation({
    mutationFn: (person: User) => updateUser(person.id, { role: otherRole(person.role) }),
    meta: { errorToast: true },
  })
  const turnOffPersonTwoFactor = useMutation({ mutationFn: resetTwoFactor, meta: { errorToast: true } })
  const removePerson = useMutation({ mutationFn: deleteUser, meta: { errorToast: true } })
  usePageTitle('People')

  async function add(person: { name: string; email: string; password: string; role: Role }) {
    await addPerson.mutateAsync(person)
    setAdding(false)
    toast.success(`${person.name} was added.`)
  }

  async function changeRole(person: User) {
    const question = roleChangeQuestion(person)
    const yes = await confirm({ ...question, cancelLabel: 'Cancel' })
    if (!yes) return
    if (await wentThrough(changeRoleOf.mutateAsync(person))) {
      toast.success(`${person.name} is now ${ROLE_LABEL[otherRole(person.role)].toLowerCase()}.`)
    }
    await people.refetch()
  }

  async function setPassword(password: string) {
    if (!passwordFor) return
    await changePerson.mutateAsync({ id: passwordFor.id, changes: { password } })
    toast.success(`The password for ${passwordFor.name} was changed.`)
    setPasswordFor(null)
  }

  async function setEmail(email: string) {
    if (!emailFor) return
    await changePerson.mutateAsync({ id: emailFor.id, changes: { email } })
    // The account menu shows the signed-in person's own address.
    if (isSelf(me, emailFor)) await loadSession()
    toast.success(
      email ? `The e-mail address of ${emailFor.name} was saved.` : `The e-mail address of ${emailFor.name} was removed.`,
    )
    setEmailFor(null)
  }

  async function turnOffTwoFactor(person: User) {
    const yes = await confirm({
      title: `Turn off two-factor sign-in for ${person.name}?`,
      description: `${person.name} then signs in with the password alone and can set up an app again. Do this only when you're sure it's really them asking, for example because they lost their phone and their backup codes.`,
      confirmLabel: 'Turn off',
      cancelLabel: 'Cancel',
    })
    if (!yes) return
    if (await wentThrough(turnOffPersonTwoFactor.mutateAsync(person.id))) {
      toast.success(`${person.name} signs in with the password alone now.`)
    }
    await people.refetch()
  }

  async function remove(person: User) {
    const yes = await confirm({
      title: `Remove ${person.name}?`,
      description: `${person.name} can no longer sign in and their access tokens stop working. This can't be undone.`,
      confirmLabel: 'Remove person',
      cancelLabel: 'Cancel',
    })
    if (!yes) return
    if (await wentThrough(removePerson.mutateAsync(person.id))) toast.success(`${person.name} was removed.`)
    await people.refetch()
  }

  return (
    <>
      <PageHeader
        title="People"
        description="Everyone who can sign in to this panel."
        actions={
          <Button data-variant="solid" onClick={() => setAdding(true)}>
            Add person
          </Button>
        }
      />
      {people.status === 'pending' ? <LoadingState label="Loading people…" /> : null}
      {people.status === 'error' ? (
        <ErrorState title="Couldn't load the people" message={errorMessage(people.error)} onRetry={() => people.refetch()} />
      ) : null}
      {people.status === 'success' ? (
        <ul className="record-list" aria-label="People">
          {people.data.map((person) => (
            <PersonRow
              key={person.id}
              person={person}
              self={isSelf(me, person)}
              onChangeRole={changeRole}
              onNewPassword={setPasswordFor}
              onEmail={setEmailFor}
              onResetTwoFactor={turnOffTwoFactor}
              onRemove={remove}
            />
          ))}
        </ul>
      ) : null}
      <AddPersonDialog open={adding} onOpenChange={setAdding} onSubmit={add} />
      <PersonEmailDialog person={emailFor} onClose={() => setEmailFor(null)} onSubmit={setEmail} />
      <NewPasswordDialog name={passwordFor?.name ?? null} onClose={() => setPasswordFor(null)} onSubmit={setPassword} />
    </>
  )
}
