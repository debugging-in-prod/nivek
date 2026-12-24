// Guards for the Phase 1 dark theme: WCAG AA contrast on the core text and
// button pairs, and no Go blue anywhere in the customer-facing app.
import { test } from 'node:test'
import assert from 'node:assert/strict'
import { readFileSync, readdirSync, statSync } from 'node:fs'
import { join } from 'node:path'

const appDir = new URL('../app/', import.meta.url).pathname
const baseCss = readFileSync(join(appDir, 'assets/css/base.css'), 'utf8')

// Resolve a custom property to a hex colour, following var() aliases.
function token(name: string, seen = new Set<string>()): string {
  assert.ok(!seen.has(name), `cycle resolving ${name}`)
  seen.add(name)
  const m = baseCss.match(new RegExp(`${name}:\\s*([^;]+);`))
  assert.ok(m, `missing token ${name}`)
  const value = m[1]!.trim()
  const alias = value.match(/^var\((--[a-z0-9-]+)\)$/)
  if (alias) return token(alias[1]!, seen)
  assert.match(value, /^#[0-9a-f]{3,6}$/i, `${name} is not a hex colour: ${value}`)
  return value
}

function luminance(hex: string): number {
  let h = hex.slice(1)
  if (h.length === 3) h = [...h].map((c) => c + c).join('')
  const [r, g, b] = [0, 2, 4].map((i) => {
    const c = parseInt(h.slice(i, i + 2), 16) / 255
    return c <= 0.03928 ? c / 12.92 : ((c + 0.055) / 1.055) ** 2.4
  })
  return 0.2126 * r! + 0.7152 * g! + 0.0722 * b!
}

function contrast(a: string, b: string): number {
  const [hi, lo] = [luminance(a), luminance(b)].sort((x, y) => y - x)
  return (hi! + 0.05) / (lo! + 0.05)
}

const AA_TEXT = 4.5
const surfaces = ['--color-background', '--color-background-soft', '--color-background-mute']

test('contrast helper matches known values', () => {
  assert.equal(contrast('#000000', '#ffffff').toFixed(1), '21.0')
  assert.equal(contrast('#777777', '#ffffff').toFixed(2), '4.48')
})

for (const fg of [
  '--color-text',
  '--color-heading',
  '--color-text-muted',
  '--color-link',
  '--color-accent',
  '--color-error',
]) {
  for (const bg of surfaces) {
    test(`AA contrast: ${fg} on ${bg}`, () => {
      const ratio = contrast(token(fg), token(bg))
      assert.ok(ratio >= AA_TEXT, `${fg} on ${bg} is ${ratio.toFixed(2)}:1`)
    })
  }
}

test('AA contrast: button labels on their fills', () => {
  const pairs: [string, string][] = [
    ['--color-accent-contrast', '--color-accent'],
    ['--color-accent-contrast', '--color-accent-hover'],
    ['--color-secondary-contrast', '--color-secondary'],
    ['--color-secondary-contrast', '--color-secondary-hover'],
  ]
  for (const [fg, bg] of pairs) {
    const ratio = contrast(token(fg), token(bg))
    assert.ok(ratio >= AA_TEXT, `${fg} on ${bg} is ${ratio.toFixed(2)}:1`)
  }
})

test('focus ring is visible against every surface (3:1 non-text)', () => {
  for (const bg of surfaces) {
    const ratio = contrast(token('--color-focus-ring'), token(bg))
    assert.ok(ratio >= 3, `focus ring on ${bg} is ${ratio.toFixed(2)}:1`)
  }
})

function walk(dir: string): string[] {
  return readdirSync(dir).flatMap((name) => {
    const p = join(dir, name)
    return statSync(p).isDirectory() ? walk(p) : [p]
  })
}

test('no Go blue in customer-facing source', () => {
  // Go brand blues (gopher blue, dark/light variants) and the old blue tokens.
  const goBlue = /#00add8|#007d9c|#5dc9e2|--nv-c-blue|go-blue/i
  const offenders = walk(appDir)
    .filter((p) => /\.(vue|css|ts)$/.test(p))
    .filter((p) => goBlue.test(readFileSync(p, 'utf8')))
  assert.deepEqual(offenders, [])
})

test('overlay page takes every colour from the shared palette', () => {
  for (const file of ['pages/overlay/index.vue', 'components/OverlaySetup.vue']) {
    const css = readFileSync(join(appDir, file), 'utf8').split('<style scoped>')[1] ?? ''
    assert.ok(css.length > 0, file)
    const literals = css.match(/:[^;{]*(#[0-9a-f]{3,8}\b|\b(rgb|hsl)a?\(|\bblue\b)[^;]*;/gi)
    assert.equal(literals, null, file)
    for (const [, name] of css.matchAll(/var\((--[a-z0-9-]+)\)/g)) {
      assert.ok(baseCss.includes(`${name}:`), `${file} uses undefined ${name}`)
    }
  }
})

test('Vue starter palette is gone', () => {
  const offenders = walk(appDir)
    .filter((p) => /\.(vue|css)$/.test(p))
    .filter((p) => /--vt-c-/.test(readFileSync(p, 'utf8')))
  assert.deepEqual(offenders, [])
})
