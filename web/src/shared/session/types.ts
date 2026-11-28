export type Role = 'admin' | 'member'

export type User = {
  id: string
  name: string
  // "" when the person has none.
  email: string
  role: Role
  created_at: string
  // Two-factor sign-in is on (a code from an app after the password).
  two_factor?: boolean
}

export type SessionInfo = {
  setup_required: boolean
  setup_complete?: boolean
  user: User | null
  via: 'session' | 'token' | null
  // Whether a forgotten password can be reset with a link sent by e-mail.
  password_reset?: boolean
}

export const ROLE_LABEL: Record<Role, string> = {
  admin: 'Administrator',
  member: 'Member',
}
