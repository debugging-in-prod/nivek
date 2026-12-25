// The DF Dashboard pages stay in app/pages/df/ but must not be publicly
// reachable: nuxt.config.ts drops their routes, so they 404 like any unknown URL.
import { test } from 'node:test'
import assert from 'node:assert/strict'
import { readFileSync, readdirSync } from 'node:fs'

type Page = { path: string }
type Config = { hooks: { 'pages:extend': (pages: Page[]) => void } }

// defineNuxtConfig is a global that Nuxt provides when it loads the config.
Object.assign(globalThis, { defineNuxtConfig: (config: unknown) => config })
const configPath = '../nuxt.config.ts'
const config = ((await import(configPath)) as { default: Config }).default

test('nuxt config: /df routes are dropped and every other route is kept', () => {
  const kept = ['/', '/commands', '/overlay', '/devlog', '/auth/landing', '/dfx']
  const pages = ['/df', '/df/citizens', '/df/help', ...kept].map((path) => ({ path }))
  config.hooks['pages:extend'](pages)
  assert.deepEqual(
    pages.map((p) => p.path),
    kept,
  )
})

test('no public page or component links to /df', () => {
  const app = new URL('../app/', import.meta.url)
  const files = readdirSync(app, { recursive: true, encoding: 'utf8' }).filter(
    (f) => /\.(vue|md)$/.test(f) && !f.startsWith('pages/df/'),
  )
  assert.ok(files.includes('pages/commands/index.vue'))
  for (const f of files) {
    assert.doesNotMatch(readFileSync(new URL(f, app), 'utf8'), /["'(]\/df(?=[/"')#?])/, f)
  }
})
