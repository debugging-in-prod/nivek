// The guided overlay setup: the real OverlaySetup.vue, driven through its
// rendered vnodes with a fake device API (see activityToggle.test.ts).
import { test, type TestContext } from 'node:test'
import assert from 'node:assert/strict'
import * as Vue from 'vue'
import type { OverlayDevice } from '../app/types/overlay.ts'
import { loadSfc } from './helpers/sfc.ts'

const device = (over: Partial<OverlayDevice> = {}): OverlayDevice => ({
  id: 1,
  user_id: 7,
  label: 'Overlay 1/2/2026',
  created_at: '2026-01-02T03:04:05Z',
  last_seen_at: null,
  revoked_at: null,
  connected: false,
  ...over,
})

// Mounts the component without a DOM and exposes what a user sees and clicks.
async function mountSetup(initial: OverlayDevice[], { failLoad = false } = {}) {
  const server = { devices: initial, failLoad, failCreate: false, mints: 0 }
  const api = async (path: string, opts: { method?: string } = {}) => {
    assert.equal(path, '/overlay/device')
    await Promise.resolve()
    if (opts.method !== 'POST') {
      if (server.failLoad) throw { statusCode: 500 }
      return { devices: server.devices }
    }
    if (server.failCreate) throw { statusCode: 500 }
    server.mints++
    const created = device({ id: 100 + server.mints })
    server.devices = [created]
    return { device: created, token: `token-${server.mints}` }
  }
  const mountHooks: (() => void)[] = []
  const unmountHooks: (() => void)[] = []
  const component = loadSfc('components/OverlaySetup.vue', {
    ref: Vue.ref,
    computed: Vue.computed,
    nextTick: Vue.nextTick,
    onMounted: (fn: () => void) => mountHooks.push(fn),
    onBeforeUnmount: (fn: () => void) => unmountHooks.push(fn),
    api,
  })
  const { setup } = component as { setup: (p: unknown, c: unknown) => unknown }
  const render = setup({}, { expose() {} }) as (ctx: unknown, cache: unknown[]) => Vue.VNode

  const all = (node: unknown): Vue.VNode[] => {
    if (Array.isArray(node)) return node.flatMap(all)
    return Vue.isVNode(node) ? [node, ...all(node.children)] : []
  }
  const textOf = (node: unknown): string => {
    if (Array.isArray(node)) return node.map(textOf).join(' ')
    if (Vue.isVNode(node)) return textOf(node.children)
    return typeof node === 'string' ? node : ''
  }
  const text = () => textOf(render({}, [])).replace(/\s+/g, ' ')
  const button = (label: string) =>
    all(render({}, [])).find((n) => n.type === 'button' && textOf(n).trim() === label)
  const settle = () => new Promise<void>((resolve) => setImmediate(resolve))

  mountHooks.forEach((fn) => fn())
  await settle()
  return {
    server,
    text,
    button,
    settle,
    unmount: () => unmountHooks.forEach((fn) => fn()),
    click: async (label: string) => {
      const found = button(label)
      assert.ok(found, `no "${label}" button`)
      found.props!.onClick()
      await settle()
    },
  }
}

// Stops the poll timer when the test ends, so the process can exit.
async function mounted(t: TestContext, ...args: Parameters<typeof mountSetup>) {
  const ui = await mountSetup(...args)
  t.after(ui.unmount)
  return ui
}

const REPLACE = 'Replace your current device token?'

test('with no device, a token is generated without a confirmation', async (t) => {
  const ui = await mounted(t, [])
  assert.match(ui.text(), /Disconnected/)
  assert.match(ui.text(), /No device paired yet/)
  await ui.click('Generate device token')
  assert.equal(ui.server.mints, 1)
  assert.match(ui.text(), /shown only once/)
  assert.match(ui.text(), /token-1/)
})

test('replacing an active token asks first, and keeping it mints nothing', async (t) => {
  const ui = await mounted(t, [device({ connected: true })])
  await ui.click('Replace device token')
  assert.equal(ui.server.mints, 0)
  assert.ok(ui.text().includes(REPLACE))
  assert.match(ui.text(), /connected now and will be disconnected/)

  await ui.click('Keep current token')
  assert.equal(ui.server.mints, 0)
  assert.ok(!ui.text().includes(REPLACE))

  await ui.click('Replace device token')
  await ui.click('Replace token')
  assert.equal(ui.server.mints, 1)
  assert.ok(!ui.text().includes(REPLACE))
  assert.match(ui.text(), /token-1/)
})

test('a device paired in another tab still triggers the confirmation', async (t) => {
  const ui = await mounted(t, [])
  ui.server.devices = [device()]
  await ui.click('Generate device token')
  assert.equal(ui.server.mints, 0)
  assert.ok(ui.text().includes(REPLACE))
})

test('an unreadable device list asks instead of assuming nothing is paired', async (t) => {
  t.mock.method(console, 'error', () => {})
  const ui = await mounted(t, [device()], { failLoad: true })
  assert.match(ui.text(), /Status unavailable/)
  await ui.click('Generate device token')
  assert.equal(ui.server.mints, 0)
  assert.match(ui.text(), /couldn’t check whether you already have a token/)
})

test('a double click on Replace token mints once', async (t) => {
  const ui = await mounted(t, [device()])
  await ui.click('Replace device token')
  const confirm = ui.button('Replace token')!
  confirm.props!.onClick()
  confirm.props!.onClick()
  await ui.settle()
  assert.equal(ui.server.mints, 1)
})

test('a failed mint shows an error and no token', async (t) => {
  t.mock.method(console, 'error', () => {})
  const ui = await mounted(t, [])
  ui.server.failCreate = true
  await ui.click('Generate device token')
  assert.match(ui.text(), /Couldn't generate a device token/)
  assert.ok(!ui.text().includes('shown only once'))
})

test('copying confirms, and says so when the browser blocks it', async (t) => {
  const written: string[] = []
  let blocked = false
  t.mock.getter(globalThis, 'navigator', () => ({
    clipboard: {
      writeText: async (s: string) => {
        if (blocked) throw new Error('denied')
        written.push(s)
      },
    },
  }))
  const ui = await mounted(t, [])
  await ui.click('Generate device token')
  await ui.click('Copy token')
  assert.deepEqual(written, ['token-1'])
  assert.ok(ui.button('Copied'))
  assert.match(ui.text(), /Now paste it into the overlay/)

  blocked = true
  await ui.click('Copied')
  assert.match(ui.text(), /blocked copying/)
  assert.ok(ui.button('Copy token'))
})

test('the badge follows the connection by itself', async (t) => {
  t.mock.timers.enable({ apis: ['setInterval'] })
  const doc = { hidden: false }
  Object.assign(globalThis, { document: doc })
  t.after(() => Reflect.deleteProperty(globalThis, 'document'))

  const ui = await mounted(t, [device()])
  assert.match(ui.text(), /Disconnected/)
  assert.match(ui.text(), /Overlay 1\/2\/2026/)
  assert.match(ui.text(), /Never/)

  ui.server.devices = [device({ connected: true, last_seen_at: '2026-01-02T03:05:00Z' })]
  doc.hidden = true
  t.mock.timers.tick(10_000)
  await ui.settle()
  assert.match(ui.text(), /Disconnected/) // no polling in a background tab

  doc.hidden = false
  t.mock.timers.tick(10_000)
  await ui.settle()
  assert.match(ui.text(), / Connected /)
  assert.ok(!ui.text().includes('Never'))
})
