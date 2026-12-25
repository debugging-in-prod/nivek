// Hydration parity for the auth-dependent shell, homepage and overlay page. The server
// renders with no session, while the browser resolves it (plugins/auth.client.ts)
// before hydrating. onMounted never runs under renderToString, so rendering with
// a resolved session gives exactly the client's first render, which must equal
// the server's HTML. Running onMounted eagerly gives the render after mount.
import { test } from 'node:test'
import assert from 'node:assert/strict'
import { readFileSync } from 'node:fs'
import * as Vue from 'vue'
import { renderToString } from 'vue/server-renderer'
import { loadSfc } from './helpers/sfc.ts'

type Auth = { initialized: boolean; user: Record<string, unknown> | null }
type Scenario = { auth: Auth; path?: string; mounted?: boolean }

const SERVER: Auth = { initialized: false, user: null }
const SIGNED_OUT: Auth = { initialized: true, user: null }
const SIGNED_IN: Auth = {
  initialized: true,
  user: { twitch_display_name: 'Streamer1' },
}

async function render(file: string, { auth, path = '/', mounted = false }: Scenario) {
  const activePanel = Vue.ref(null)
  const autoImports = {
    ref: Vue.ref,
    computed: Vue.computed,
    watch: Vue.watch,
    onMounted: mounted ? (fn: () => void) => fn() : Vue.onMounted,
    useAuthStore: () => auth,
    useRoute: () => ({ path, fullPath: path }),
    useDashPanels: () => ({ activePanel, togglePanel() {}, selectPanel() {} }),
    useHead: () => {},
    navigateTo: async () => {},
    BUILD_VERSION: 'test',
  }
  const app = Vue.createSSRApp(loadSfc(file, autoImports))
  app.component('Navigation', loadSfc('components/Navigation.vue', autoImports))
  app.component('NuxtLink', {
    props: ['to'],
    setup: (props, { slots }) => {
      return () => Vue.h('a', { href: props.to }, slots.default?.())
    },
  })
  const stubs = ['Logout', 'BotStats', 'BotOptInToggle', 'AutoShout', 'FishScore', 'DadResponses']
  stubs.push(
    'OverlaySetup',
    'PersonalGreeting',
    'Promos',
    'Stalk',
    'BitsGoal',
    'CurrencySettings',
    'CustomCommands',
    'CommandSettings',
  )
  for (const name of stubs) {
    app.component(name, { render: () => Vue.h('i', { 'data-stub': name }) })
  }
  return renderToString(app)
}

const count = (html: string, needle: string) => html.split(needle).length - 1
const rootClass = (html: string) => html.match(/<div class="([^"]*)"/)?.[1]?.split(' ') ?? []

const PAGE = 'pages/index.vue'
const LAYOUT = 'layouts/default.vue'
const OVERLAY = 'pages/overlay/index.vue'

for (const [state, auth] of [
  ['signed out', SIGNED_OUT],
  ['signed in', SIGNED_IN],
] as const) {
  test(`homepage: first client render matches the server (${state})`, async () => {
    const server = await render(PAGE, { auth: SERVER })
    assert.deepEqual(rootClass(server), ['auth-loading'])
    assert.equal(await render(PAGE, { auth }), server)
  })

  test(`overlay: first client render matches the server (${state})`, async () => {
    const server = await render(OVERLAY, { auth: SERVER, path: '/overlay' })
    assert.ok(server.includes('id="overlay-heading"'), 'the showcase is server-rendered')
    assert.ok(server.includes('Checking your session…'))
    assert.ok(!server.includes('Sign in with Twitch'))
    assert.ok(!server.includes('data-stub="OverlaySetup"'))
    assert.equal(await render(OVERLAY, { auth, path: '/overlay' }), server)
  })

  test(`layout: the Overlay link is in the nav (${state})`, async () => {
    for (const mounted of [false, true]) {
      const html = await render(LAYOUT, { auth, path: '/overlay', mounted })
      assert.match(html, /<a[^>]*href="\/overlay"[^>]*aria-current="page"/)
    }
  })

  test(`layout: the DF Dashboard is not in the nav (${state})`, async () => {
    for (const mounted of [false, true]) {
      const html = await render(LAYOUT, { auth, mounted })
      assert.ok(html.includes('href="/commands"'), 'the nav is rendered')
      assert.ok(!html.includes('href="/df'))
      assert.ok(!html.includes('DF Dashboard'))
    }
  })

  for (const path of ['/', '/commands', '/devlog', '/overlay']) {
    test(`layout: first client render matches the server (${state}, ${path})`, async () => {
      const server = await render(LAYOUT, { auth: SERVER, path })
      assert.ok(rootClass(server).includes('shell--public'))
      assert.equal(await render(LAYOUT, { auth, path }), server)
    })
  }
}

test('homepage: swaps the placeholder for the real root after mount', async () => {
  const out = await render(PAGE, { auth: SIGNED_OUT, mounted: true })
  assert.deepEqual(rootClass(out), ['home'])
  assert.ok(out.includes('id="hero-heading"'))
  const signedIn = await render(PAGE, { auth: SIGNED_IN, mounted: true })
  assert.deepEqual(rootClass(signedIn), ['dashboard'])
  const pending = await render(PAGE, { auth: SERVER, mounted: true })
  assert.deepEqual(rootClass(pending), ['auth-loading'])
})

test('homepage: the personalised greeting mounts only when the profile enables it', async () => {
  const off = await render(PAGE, { auth: SIGNED_IN, mounted: true })
  assert.ok(!off.includes('data-stub="PersonalGreeting"'))
  const auth = { ...SIGNED_IN, user: { ...SIGNED_IN.user, greeting_enabled: true } }
  const on = await render(PAGE, { auth, mounted: true })
  assert.ok(on.includes('data-stub="PersonalGreeting"'))
})

test('overlay: signed out after mount offers sign-in and hides the setup steps', async () => {
  const html = await render(OVERLAY, { auth: SIGNED_OUT, mounted: true })
  assert.match(html, /<a class="btn btn-twitch btn-lg" href="\/api\/auth\/twitch\/start"/)
  assert.ok(!html.includes('data-stub="OverlaySetup"'))
  assert.ok(!html.includes('/api/overlay/download'))
})

test('overlay: signed in after mount shows the setup steps instead of sign-in', async () => {
  const html = await render(OVERLAY, { auth: SIGNED_IN, mounted: true })
  assert.ok(html.includes('data-stub="OverlaySetup"'))
  assert.ok(!html.includes('Sign in with Twitch'))
})

test('overlay: the unfinished-software notice is always on the page', async () => {
  for (const auth of [SERVER, SIGNED_OUT, SIGNED_IN]) {
    for (const mounted of [false, true]) {
      assert.match(await render(OVERLAY, { auth, mounted }), /this is unfinished software/)
    }
  }
})

test('layout: signed out after mount keeps the public shell and offers sign-in', async () => {
  const html = await render(LAYOUT, { auth: SIGNED_OUT, mounted: true })
  assert.deepEqual(rootClass(html), ['shell', 'shell--public'])
  assert.equal(count(html, 'id="shell-nav"'), 1)
  assert.ok(html.includes('Sign in with Twitch'))
  assert.ok(!html.includes('data-stub="Logout"'))
})

test('layout: signed in after mount switches to the app shell', async () => {
  const html = await render(LAYOUT, { auth: SIGNED_IN, mounted: true })
  assert.deepEqual(rootClass(html), ['shell', 'shell--app'])
  assert.equal(count(html, 'id="shell-nav"'), 1)
  assert.match(html, /<div class="topbar-user">.*data-stub="Logout"/s)
  assert.ok(!html.includes('topbar-nav'))
  assert.ok(html.includes('href="/overlay"'))
})

test('layout: /df routes opt out of the width cap in both shells', async () => {
  for (const auth of [SIGNED_OUT, SIGNED_IN]) {
    for (const path of ['/df', '/df/citizens', '/df/help']) {
      const html = await render(LAYOUT, { auth, path, mounted: true })
      assert.ok(rootClass(html).includes('shell--wide'), path)
    }
    const home = await render(LAYOUT, { auth, path: '/', mounted: true })
    assert.ok(!rootClass(home).includes('shell--wide'))
  }
})

test('layout: the wide rule comes after the caps it overrides', () => {
  const css = readFileSync(new URL(`../app/${LAYOUT}`, import.meta.url), 'utf8')
  const wide = css.search(/\.shell--wide \.content \{\s*max-width: none;/)
  // Equal specificity, so source order decides.
  assert.ok(wide > css.indexOf('.shell--public .content {'))
  assert.ok(wide > css.indexOf('.shell--app .content {'))
})
