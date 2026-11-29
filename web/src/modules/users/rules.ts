import { validateEmail, validatePassword, validateUserName, type Role, type User } from '../../shared/session/index.ts'
import type { MoreAction } from '../../shared/ui/index.ts'

export function otherRole(role: Role): Role {
  return role === 'admin' ? 'member' : 'admin'
}

export function isSelf(current: User, target: User): boolean {
  return current.id === target.id
}

export const EMAIL_HINT = 'Used to send a link when the person forgets their password. They can also sign in with it.'

export type NewUserErrors = { name?: string; email?: string; password?: string }

// The e-mail address is optional: empty is fine, anything else has to look like an address.
export function validateOptionalEmail(email: string): string | null {
  return email.trim() ? validateEmail(email) : null
}

export function validateNewUser(name: string, password: string, email = ''): NewUserErrors {
  const errors: NewUserErrors = {}
  const nameError = validateUserName(name)
  if (nameError) errors.name = nameError
  const emailError = validateOptionalEmail(email)
  if (emailError) errors.email = emailError
  const passwordError = validatePassword(password)
  if (passwordError) errors.password = passwordError
  return errors
}

type PersonHandlers = {
  onChangeRole: (person: User) => unknown
  onEmail: (person: User) => unknown
  onResetTwoFactor: (person: User) => unknown
  onRemove: (person: User) => unknown
}

// Setting a new password stays a button on the row; the rarer actions go into its More menu.
export function personMoreActions(person: User, self: boolean, on: PersonHandlers): MoreAction[] {
  const actions: MoreAction[] = [
    {
      id: 'email',
      label: person.email ? 'Change e-mail address' : 'Add e-mail address',
      onSelect: () => on.onEmail(person),
    },
  ]
  if (!self) {
    actions.push({
      id: 'role',
      label: person.role === 'admin' ? 'Make member' : 'Make administrator',
      onSelect: () => on.onChangeRole(person),
    })
  }
  if (person.two_factor && !self) {
    actions.push({ id: 'two-factor', label: 'Turn off two-factor sign-in', onSelect: () => on.onResetTwoFactor(person) })
  }
  if (!self) actions.push({ id: 'remove', label: 'Remove', destructive: true, onSelect: () => on.onRemove(person) })
  return actions
}

export function roleChangeQuestion(user: User): { title: string; description: string; confirmLabel: string } {
  if (user.role === 'admin') {
    return {
      title: `Make ${user.name} a member?`,
      description: `${user.name} will only see their own sites and can no longer manage people.`,
      confirmLabel: 'Make member',
    }
  }
  return {
    title: `Make ${user.name} an administrator?`,
    description: `${user.name} will see every site and be able to manage people and read the activity.`,
    confirmLabel: 'Make administrator',
  }
}
