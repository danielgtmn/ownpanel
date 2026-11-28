import { ApiError, errorMessage } from '../api/index.ts'

export function signInErrorMessage(error: unknown): string {
  if (error instanceof ApiError && error.status === 401) {
    return "That name and password don't match. Check them and try again."
  }
  return errorMessage(error)
}

// Messages for the code asked for after the password.
export function codeErrorMessage(error: unknown): string {
  if (error instanceof ApiError && error.code === 'invalid_code') {
    return "That code didn't work. Codes from the app change every 30 seconds and each one works once; backup codes work once too."
  }
  if (error instanceof ApiError && error.code === 'sign_in_expired') {
    return 'This took too long. Sign in again with your password.'
  }
  return errorMessage(error)
}
