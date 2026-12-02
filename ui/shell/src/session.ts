import { reactive } from 'vue'
import { clearToken, readToken, storeToken } from './auth'

/**
 * Who is signed in, for the whole shell. `refused` is set when the API
 * turned the token away, so the prompt can say why it is back rather than
 * look like a fresh visit.
 */
export const session = reactive<{ token?: string; refused: boolean }>({ token: readToken(), refused: false })

export function signIn(token: string): void {
  storeToken(token)
  session.token = token
  session.refused = false
}

/** The API refused the token: forget it and ask again. */
export function refuse(): void {
  clearToken()
  session.token = undefined
  session.refused = true
}

export function signOut(): void {
  clearToken()
  session.token = undefined
  session.refused = false
}
