import { BASE_URL } from './playwright.config'
import { TOKEN } from './fixtures'

/**
 * Waits for the stack to be ready to test: flow-api answers, the UI is
 * embedded, and the synthetic exporters' flows have landed, so a screen
 * that shows nothing is a failure and not a slow start.
 */
export default async function setup() {
  const deadline = Date.now() + 180_000
  let last = 'no answer'
  while (Date.now() < deadline) {
    try {
      const to = new Date()
      const from = new Date(to.getTime() - 15 * 60_000)
      const q = new URLSearchParams({ from: from.toISOString(), to: to.toISOString(), limit: '1' })
      const [mod, flows] = await Promise.all([
        fetch(`${BASE_URL}/v1/module`, { headers: { Authorization: `Bearer ${TOKEN}` } }),
        fetch(`${BASE_URL}/v1/flows?${q}`, { headers: { Authorization: `Bearer ${TOKEN}` } }),
      ])
      const m = mod.ok ? ((await mod.json()) as { ui_entry: string | null }) : undefined
      const f = flows.ok ? ((await flows.json()) as { data: unknown[] }) : undefined
      if (m && !m.ui_entry) throw new Error('this flow-api serves no UI: build it with the UI embedded (make ui, or the api image)')
      if (m && f?.data.length) return
      last = `module ${mod.status}, flows ${flows.status} with ${f?.data.length ?? 0} rows`
    } catch (e) {
      if (e instanceof Error && e.message.startsWith('this flow-api')) throw e
      last = String(e)
    }
    await new Promise((r) => setTimeout(r, 2_000))
  }
  throw new Error(`the stack at ${BASE_URL} has no flows to test against after 3 minutes (${last}); is docker-compose.dev.yml up?`)
}
