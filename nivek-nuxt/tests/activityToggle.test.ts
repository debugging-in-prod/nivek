// The per-activity On/Off switches: the real ActivityToggle.vue and
// useActivityToggles.ts, driven through their rendered vnodes with a fake API.
import { test } from 'node:test'
import assert from 'node:assert/strict'
import { readFileSync } from 'node:fs'
import * as Vue from 'vue'
import { renderToString } from 'vue/server-renderer'
import { settingsOutOfSync, statesFromSettings } from '../app/utils/activity.ts'
import type { ActivityKey, ActivityStates } from '../app/types/activity.ts'
import type { CommandSetting } from '../app/types/commands.ts'
import { loadModule, loadSfc } from './helpers/sfc.ts'

type Call = { path: string; method: string; body?: { enabled: boolean } }
type Toggles = {
  states: Vue.Ref<ActivityStates>
  loadActivities: () => Promise<void>
  mergeStates: (s: ActivityStates) => void
}

const ALL_ON: ActivityStates = {
  autoshout: true,
  dad: true,
  fishing: true,
  stalk: true,
  goal: true,
}

// One browser session: shared useState, a fake core-api, and switches in it.
function session(saved: ActivityStates = ALL_ON) {
  const server = { saved: { ...saved }, fail: null as unknown, calls: [] as Call[] }
  const shared: Record<string, Vue.Ref> = {}
  const api = async (path: string, opts: { method?: string; body?: { enabled: boolean } } = {}) => {
    server.calls.push({ path, method: opts.method ?? 'GET', body: opts.body })
    await Promise.resolve()
    if (server.fail) throw server.fail
    if (!opts.body) return { activities: { ...server.saved } }
    const key = path.split('/').pop() as ActivityKey
    server.saved[key] = opts.body.enabled
    return { key, enabled: opts.body.enabled }
  }
  const { useActivityToggles } = loadModule('composables/useActivityToggles.ts', {
    api,
    useState: (key: string, init: () => unknown) => (shared[key] ??= Vue.ref(init())),
  }) as { useActivityToggles: () => Toggles }
  const component = loadSfc('components/ActivityToggle.vue', {
    ref: Vue.ref,
    computed: Vue.computed,
    onMounted: () => {},
    useActivityToggles,
  })
  return { server, component, toggles: useActivityToggles() }
}

const propsFor = (activity: ActivityKey) => ({
  activity,
  label: 'Fishing',
  onHint: 'Running.',
  offHint: 'Paused, data kept.',
})

const html = (component: Vue.Component, activity: ActivityKey = 'fishing') =>
  renderToString(Vue.createSSRApp(component, propsFor(activity)))

// Runs setup once and exposes the live switch, without a DOM.
function mountSwitch(component: Vue.Component, activity: ActivityKey = 'fishing') {
  const { setup } = component as { setup: (p: unknown, c: unknown) => unknown }
  const render = setup(propsFor(activity), { expose() {} }) as (
    ctx: unknown,
    cache: unknown[],
  ) => Vue.VNode
  const all = (node: unknown): Vue.VNode[] => {
    if (Array.isArray(node)) return node.flatMap(all)
    return Vue.isVNode(node) ? [node, ...all(node.children)] : []
  }
  const nodes = () => all(render({}, []))
  const byRole = (role: string) => nodes().find((n) => n.props?.role === role)
  return {
    click: () => (byRole('switch')!.props!.onClick as () => Promise<void>)(),
    checked: () => byRole('switch')!.props!['aria-checked'],
    disabled: () => byRole('switch')!.props!['aria-disabled'],
    status: () => byRole('status')!.children,
    alert: () => byRole('alert')?.children,
  }
}

test('renders an accessible switch that reflects the saved state', async () => {
  const { component, toggles } = session({ ...ALL_ON, dad: false })
  await toggles.loadActivities()

  const on = await html(component)
  const button = on.match(/<button[^>]*role="switch"[^>]*>/)?.[0] ?? ''
  assert.match(button, /type="button"/) // native button: Tab, Space and Enter work
  assert.match(button, /aria-checked="true"/)
  assert.doesNotMatch(button, /disabled/)
  assert.match(button, /aria-describedby="activity-fishing-hint"/)
  assert.match(on, /id="activity-fishing-hint"[^>]*>Running\./)
  assert.match(on, /switch-label[^>]*>Fishing</)

  const off = await html(component, 'dad')
  assert.match(off, /role="switch"[^>]*aria-checked="false"/)
  assert.match(off, /Paused, data kept\./)
})

test('before the state is known the switch is inert and says it is loading', async () => {
  const { component, server } = session()
  const out = await html(component)
  assert.match(out, /aria-disabled="true"/)
  assert.match(out, /Loading…/)
  // Deterministic markup, so server and first client render agree.
  assert.equal(await html(component), out)
  await mountSwitch(component).click()
  assert.deepEqual(server.calls, [])
})

test('panels mounted together load the switches once', async () => {
  const { server, toggles } = session()
  await Promise.all([1, 2, 3, 4, 5].map(() => toggles.loadActivities()))
  assert.equal(server.calls.length, 1)
})

test('toggling saves, ignores a second click while saving, then confirms', async () => {
  const { component, server, toggles } = session()
  await toggles.loadActivities()
  const sw = mountSwitch(component)

  const saving = sw.click()
  assert.equal(sw.status(), 'Saving…')
  assert.equal(sw.disabled(), 'true')
  assert.equal(sw.checked(), 'true') // moves only once the server confirms
  await sw.click()
  await saving

  assert.deepEqual(server.calls.slice(1), [
    { path: '/channel/activities/fishing', method: 'PUT', body: { enabled: false } },
  ])
  assert.equal(sw.checked(), 'false')
  assert.equal(sw.status(), 'Saved')
  assert.deepEqual(toggles.states.value, { ...ALL_ON, fishing: false })
})

test('a failed save shows an error and keeps the saved state', async (t) => {
  t.mock.method(console, 'error', () => {})
  const { component, server, toggles } = session()
  await toggles.loadActivities()
  const sw = mountSwitch(component)
  server.fail = { statusCode: 500 }
  await sw.click()
  assert.equal(sw.checked(), 'true')
  assert.equal(sw.disabled(), undefined)
  assert.equal(sw.alert(), "Couldn't update Fishing. Please try again.")
})

test('a failed load shows Unknown with a retry, never a guess', async (t) => {
  t.mock.method(console, 'error', () => {})
  const { component, server, toggles } = session()
  server.fail = { statusCode: 500 }
  await toggles.loadActivities()
  const out = await html(component)
  assert.match(out, /Unknown/)
  assert.match(out, /role="alert"/)
  assert.match(out, /Try again/)
  server.fail = null
  await toggles.loadActivities()
  assert.match(await html(component), /aria-checked="true"/)
})

const setting = (over: Partial<CommandSetting>): CommandSetting => ({
  command_id: 1,
  trigger: '!fish',
  description: '',
  default_enabled: true,
  default_min_role: 'everyone',
  default_cooldown_secs: 0,
  enabled: null,
  min_role: null,
  cooldown_secs: null,
  ...over,
})

test('Command Settings and the switches stay in sync both ways', () => {
  const fish = setting({})
  const goal = setting({ command_id: 2, trigger: '!goal', enabled: false })
  const bread = setting({ command_id: 3, trigger: '!bread', enabled: false })
  const rows = [fish, goal, bread]

  assert.deepEqual(statesFromSettings(rows), { fishing: true, goal: false })
  assert.deepEqual(settingsOutOfSync(rows, { ...ALL_ON, goal: false }), [])
  assert.deepEqual(settingsOutOfSync(rows, { ...ALL_ON, fishing: false }), [
    { setting: fish, enabled: false },
    { setting: goal, enabled: true },
  ])
  assert.deepEqual(settingsOutOfSync(rows, {}), []) // unknown states change nothing
})

test('every activity panel has its switch', () => {
  const panels: Record<string, ActivityKey> = {
    AutoShout: 'autoshout',
    DadResponses: 'dad',
    FishScore: 'fishing',
    Stalk: 'stalk',
    BitsGoal: 'goal',
  }
  for (const [name, key] of Object.entries(panels)) {
    const src = readFileSync(new URL(`../app/components/${name}.vue`, import.meta.url), 'utf8')
    assert.match(src, new RegExp(`<ActivityToggle\\s+activity="${key}"`), name)
  }
})
