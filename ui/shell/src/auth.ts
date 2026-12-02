// The credential, and the one place it is kept. Modules never see this
// file: they get a token provider (main.ts) and report a refusal back.

const STORAGE_KEY = 'flowsvc.token'

/** The token this tab signed in with, if any. */
export function readToken(): string | undefined {
  try {
    return sessionStorage.getItem(STORAGE_KEY) ?? undefined
  } catch {
    // Private windows and blocked site data throw: no stored token.
    return undefined
  }
}

export function storeToken(token: string): void {
  try {
    sessionStorage.setItem(STORAGE_KEY, token)
  } catch {
    // The app still works for this tab; the token is not remembered.
  }
}

export function clearToken(): void {
  try {
    sessionStorage.removeItem(STORAGE_KEY)
  } catch {
    /* nothing stored, nothing to clear */
  }
}
