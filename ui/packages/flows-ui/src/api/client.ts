import type { ModuleContext } from '@jp2195/ui-kit'
import { client } from './generated/client.gen'

/** The host's context, as last configured. */
let current: ModuleContext | undefined
let intercepting = false

/**
 * Configures the generated client when the host mounts the module. Every
 * call this module makes goes through it, so this is the only place a
 * credential reaches a request.
 *
 * `auth` is a callback rather than an Authorization header: the client
 * consults it only for operations the contract secures, so GET
 * /v1/openapi.yaml (`security: []`) goes without the token, as the
 * contract says. It asks the host's provider on every request, so a token
 * the operator replaces is used from the next call on.
 *
 * baseUrl is the host's apiBase: '' standalone, where the generated
 * same-origin /v1 paths are right as they are; the gateway prefix inside
 * the console.
 */
export function configureClient(ctx: ModuleContext): void {
  current = ctx
  client.setConfig({ baseUrl: ctx.apiBase || undefined, auth: () => current?.token() })
  // Registered once: the client keeps every interceptor it is given, and a
  // second configure must not report one refusal twice.
  if (!intercepting) {
    intercepting = true
    client.interceptors.response.use((response) => {
      // A 401 is the gate's answer, never a handler's, so it always means
      // the credential: the host asks for another.
      if (response.status === 401) current?.onUnauthorized()
      return response
    })
  }
}
