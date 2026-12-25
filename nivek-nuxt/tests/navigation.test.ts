import { test } from 'node:test'
import assert from 'node:assert/strict'
import {
  DASH_PANELS,
  dashPanelLabel,
  isFullWidthRoute,
  isNavLinkActive,
  pageTitleFor,
  siteNavLinks,
} from '../app/utils/navigation.ts'

for (const signedIn of [false, true]) {
  test(`siteNavLinks: Overlay is listed for everyone (signedIn: ${signedIn})`, () => {
    const links = siteNavLinks({ signedIn })
    assert.deepEqual(
      links.map((l) => l.to),
      ['/', '/commands', '/overlay', '/devlog'],
    )
    assert.ok(!links.some((l) => l.to.startsWith('/df') || /\bDF\b/.test(l.label)))
    assert.equal(links[0]?.label, signedIn ? 'Dashboard' : 'Home')
  })
}

test('isNavLinkActive: home matches only the root', () => {
  assert.equal(isNavLinkActive('/', '/'), true)
  assert.equal(isNavLinkActive('/?x=1', '/'), true)
  assert.equal(isNavLinkActive('/commands', '/'), false)
})

test('isNavLinkActive: sections match their sub-pages but not prefixes', () => {
  assert.equal(isNavLinkActive('/overlay', '/overlay'), true)
  assert.equal(isNavLinkActive('/overlay/help', '/overlay'), true)
  assert.equal(isNavLinkActive('/overlay/', '/overlay'), true)
  assert.equal(isNavLinkActive('/overlayx', '/overlay'), false)
  assert.equal(isNavLinkActive('/commands#top', '/commands'), true)
})

test('isFullWidthRoute: /df and its sub-pages only', () => {
  for (const p of ['/df', '/df/', '/df/citizens', '/df/help', '/df?z=1']) {
    assert.equal(isFullWidthRoute(p), true, p)
  }
  for (const p of ['/', '/commands', '/devlog', '/overlay', '/dfx']) {
    assert.equal(isFullWidthRoute(p), false, p)
  }
})

test('pageTitleFor: maps routes to top-bar titles', () => {
  assert.equal(pageTitleFor('/commands', true), 'Commands')
  assert.equal(pageTitleFor('/overlay', true), 'Overlay')
  assert.equal(pageTitleFor('/devlog', false), 'Devlog')
  assert.equal(pageTitleFor('/auth/landing', false), 'Signing in…')
  assert.equal(pageTitleFor('/', true), 'Dashboard')
  assert.equal(pageTitleFor('/', false), 'Home')
})

test('DASH_PANELS: unique ids, labels and summaries for every panel', () => {
  const ids = DASH_PANELS.map((p) => p.id)
  assert.equal(new Set(ids).size, ids.length)
  assert.deepEqual(ids, [
    'autoshout',
    'fishing',
    'dad',
    'promo',
    'stalk',
    'goal',
    'currency',
    'customcmd',
    'cmdsettings',
  ])
  for (const p of DASH_PANELS) {
    assert.ok(p.label.length > 0, `${p.id} label`)
    assert.ok(p.summary.length > 0, `${p.id} summary`)
  }
})

test('dashPanelLabel: resolves ids and null', () => {
  assert.equal(dashPanelLabel('promo'), 'Recurring Messages')
  assert.equal(dashPanelLabel(null), null)
})
