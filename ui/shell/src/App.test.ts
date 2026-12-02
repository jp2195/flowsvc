import { mount } from '@vue/test-utils'
import { createMemoryHistory } from 'vue-router'
import { beforeEach, describe, expect, it } from 'vitest'
import App from './App.vue'
import { modules } from './modules'
import { buildRouter } from './router'
import { refuse, session, signOut } from './session'

function app() {
  return mount(App, { global: { plugins: [buildRouter(modules, createMemoryHistory())] } })
}

beforeEach(() => {
  signOut()
  sessionStorage.clear()
})

describe('App', () => {
  it('asks for a token before showing any screen', () => {
    const w = app()
    expect(w.find('form').exists()).toBe(true)
    expect(w.find('main.main').exists()).toBe(false)
    expect(w.find('[data-refused]').exists()).toBe(false)
  })

  it('shows the chrome once signed in, and keeps the token for the tab', async () => {
    const w = app()
    await w.find('input').setValue('  dev-token  ')
    await w.find('form').trigger('submit')
    expect(session.token).toBe('dev-token')
    expect(sessionStorage.getItem('flowsvc.token')).toBe('dev-token')
    expect(w.find('.wordmark').text()).toBe('Flows')
  })

  it('returns to the prompt, saying why, when the API refuses the token', async () => {
    const w = app()
    await w.find('input').setValue('old-token')
    await w.find('form').trigger('submit')
    refuse()
    await w.vm.$nextTick()
    expect(w.find('[data-refused]').exists()).toBe(true)
    expect(sessionStorage.getItem('flowsvc.token')).toBeNull()
  })

  it('signs out to a plain prompt', async () => {
    const w = app()
    await w.find('input').setValue('dev-token')
    await w.find('form').trigger('submit')
    await w.find('[data-sign-out]').trigger('click')
    expect(w.find('form').exists()).toBe(true)
    expect(w.find('[data-refused]').exists()).toBe(false)
    expect(sessionStorage.getItem('flowsvc.token')).toBeNull()
  })
})
