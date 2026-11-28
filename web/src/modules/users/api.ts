import { encodeSegment, request } from '../../shared/api/index.ts'
import type { Role, User } from '../../shared/session/index.ts'

export function listUsers(): Promise<User[]> {
  return request<User[]>('/users')
}

export function createUser(user: { name: string; email: string; password: string; role: Role }): Promise<User> {
  return request<User>('/users', { method: 'POST', body: user })
}

export function updateUser(id: string, changes: { role?: Role; password?: string; email?: string }): Promise<User> {
  return request<User>(`/users/${encodeSegment(id)}`, { method: 'PUT', body: changes })
}

export function deleteUser(id: string): Promise<void> {
  return request<void>(`/users/${encodeSegment(id)}`, { method: 'DELETE' })
}

// Turns two-factor sign-in off for someone who lost their app and backup codes.
export function resetTwoFactor(id: string): Promise<User> {
  return request<User>(`/users/${encodeSegment(id)}/two-factor`, { method: 'DELETE' })
}
