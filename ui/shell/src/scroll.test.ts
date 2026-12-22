import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { tallEnough } from './scroll'

let height = 0
beforeEach(() => {
  vi.useFakeTimers()
  height = window.innerHeight
  vi.spyOn(document.documentElement, 'scrollHeight', 'get').mockImplementation(() => height)
})
afterEach(() => {
  vi.useRealTimers()
  vi.restoreAllMocks()
})

describe('tallEnough', () => {
  it('waits for the rows that make the page as tall as it was', async () => {
    let done: boolean | undefined
    void tallEnough(1500, () => true).then((v) => (done = v))
    await vi.advanceTimersByTimeAsync(500)
    expect(done).toBeUndefined()
    height += 2000
    await vi.advanceTimersByTimeAsync(100)
    expect(done).toBe(true)
  })

  it('gives up on a page that stays short, and on one the reader left', async () => {
    const short = tallEnough(1500, () => true)
    await vi.advanceTimersByTimeAsync(4000)
    expect(await short).toBe(false)
    expect(await tallEnough(0, () => false)).toBe(false)
  })
})
