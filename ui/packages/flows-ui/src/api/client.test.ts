import { afterEach, describe, expect, it, vi } from 'vitest'
import { configureClient } from './client'
import { getDimensions, getOpenApi } from './generated'

function stubFetch(status = 200) {
  const seen: Request[] = []
  vi.stubGlobal(
    'fetch',
    vi.fn(async (req: Request) => {
      seen.push(req)
      return new Response(status === 200 ? '{}' : '{"error":{"code":"unauthorized","message":"no"}}', {
        status,
        headers: { 'Content-Type': 'application/json' },
      })
    }),
  )
  return seen
}

afterEach(() => vi.unstubAllGlobals())

describe('configureClient', () => {
  const base = window.location.origin

  it('sends the token to secured operations and not to public ones', async () => {
    configureClient({ apiBase: base, token: () => 'secret-token', onUnauthorized: () => {} })
    const seen = stubFetch()
    await getDimensions()
    await getOpenApi()
    expect(seen[0].headers.get('Authorization')).toBe('Bearer secret-token')
    expect(seen[1].headers.get('Authorization')).toBeNull()
  })

  it('asks the provider on every request, so a replaced token is used next', async () => {
    let token = 'first'
    configureClient({ apiBase: base, token: () => token, onUnauthorized: () => {} })
    const seen = stubFetch()
    await getDimensions()
    token = 'second'
    await getDimensions()
    expect(seen.map((r) => r.headers.get('Authorization'))).toEqual(['Bearer first', 'Bearer second'])
  })

  it('puts the API under the host-given base', async () => {
    configureClient({ apiBase: `${base}/api/flows`, token: () => 't', onUnauthorized: () => {} })
    const seen = stubFetch()
    await getDimensions()
    expect(new URL(seen[0].url).pathname).toBe('/api/flows/v1/dimensions')
  })

  it('reports a refused token once, to the context configured last', async () => {
    const stale = vi.fn()
    const live = vi.fn()
    configureClient({ apiBase: base, token: () => 't', onUnauthorized: stale })
    configureClient({ apiBase: base, token: () => 't', onUnauthorized: live })
    stubFetch(401)
    await getDimensions()
    expect(live).toHaveBeenCalledTimes(1)
    expect(stale).not.toHaveBeenCalled()
  })
})
