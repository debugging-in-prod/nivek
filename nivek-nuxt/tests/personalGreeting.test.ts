// The real PersonalGreeting.vue with a fake API (see overlaySetup.test.ts).
import { test, type TestContext } from 'node:test'
import assert from 'node:assert/strict'
import * as Vue from 'vue'
import type { GreetingResponse } from '../app/types/greeting.ts'
import { loadSfc } from './helpers/sfc.ts'

const settle = () => new Promise<void>((resolve) => setImmediate(resolve))

// Answers each request with the next response, repeating the last one.
async function mountGreeting(t: TestContext, responses: (GreetingResponse | Error)[]) {
  t.mock.timers.enable({ apis: ['setTimeout'] })
  let calls = 0
  const api = async (path: string) => {
    assert.equal(path, '/greeting')
    const res = responses[Math.min(calls++, responses.length - 1)]!
    if (res instanceof Error) throw res
    return res
  }
  const mountHooks: (() => void)[] = []
  const unmountHooks: (() => void)[] = []
  const component = loadSfc('components/PersonalGreeting.vue', {
    ref: Vue.ref,
    onMounted: (fn: () => void) => mountHooks.push(fn),
    onBeforeUnmount: (fn: () => void) => unmountHooks.push(fn),
    api,
  })
  const { setup } = component as { setup: (p: unknown, c: unknown) => unknown }
  const render = setup({}, { expose() {} }) as (ctx: unknown, cache: unknown[]) => Vue.VNode
  const node = () => render({}, [])
  assert.equal(node().type, Vue.Comment, 'nothing is rendered before the response')
  mountHooks.forEach((fn) => fn())
  await settle()
  return {
    node,
    calls: () => calls,
    tick: async () => {
      t.mock.timers.tick(5_000)
      await settle()
    },
    unmount: () => unmountHooks.forEach((fn) => fn()),
  }
}

test('shows the line and stops asking', async (t) => {
  const ui = await mountGreeting(t, [{ greeting: 'Chat loves the new base!' }])
  assert.equal(ui.node().type, 'p')
  assert.equal(ui.node().children, 'Chat loves the new base!')
  await ui.tick()
  assert.equal(ui.calls(), 1)
})

test('an empty response renders nothing and is not retried', async (t) => {
  const ui = await mountGreeting(t, [{}])
  assert.equal(ui.node().type, Vue.Comment)
  await ui.tick()
  assert.equal(ui.calls(), 1)
})

test('a pending greeting appears once it is ready', async (t) => {
  const ui = await mountGreeting(t, [{ pending: true }, { greeting: 'Welcome back!' }])
  assert.equal(ui.node().type, Vue.Comment)
  await ui.tick()
  assert.equal(ui.node().children, 'Welcome back!')
})

test('retries are bounded', async (t) => {
  const ui = await mountGreeting(t, [{ pending: true }])
  for (let i = 0; i < 10; i++) await ui.tick()
  assert.equal(ui.calls(), 7)
})

test('unmounting cancels the retry', async (t) => {
  const ui = await mountGreeting(t, [{ pending: true }])
  ui.unmount()
  await ui.tick()
  assert.equal(ui.calls(), 1)
})

test('a failed request renders nothing', async (t) => {
  t.mock.method(console, 'error', () => {})
  const ui = await mountGreeting(t, [new Error('offline')])
  assert.equal(ui.node().type, Vue.Comment)
})
