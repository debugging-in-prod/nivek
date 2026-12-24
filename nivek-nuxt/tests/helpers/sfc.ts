// Loads real SFCs and composables for `node --test`, passing Nuxt's auto-imports
// in as function arguments.
import assert from 'node:assert/strict'
import { readFileSync } from 'node:fs'
import { createRequire } from 'node:module'
import ts from 'typescript'
import type * as Vue from 'vue'
import { compileScript, parse } from 'vue/compiler-sfc'
import * as activity from '../../app/utils/activity.ts'
import * as constants from '../../app/utils/constants.ts'
import * as errors from '../../app/utils/errorMessage.ts'
import * as navigation from '../../app/utils/navigation.ts'

const require = createRequire(import.meta.url)
const modules: Record<string, unknown> = {
  '~/utils/activity': activity,
  '~/utils/constants': constants,
  '~/utils/errorMessage': errors,
  '~/utils/navigation': navigation,
}

const read = (file: string) => readFileSync(new URL(`../../app/${file}`, import.meta.url), 'utf8')

function evaluate(source: string, autoImports: Record<string, unknown>): Record<string, unknown> {
  const js = ts.transpileModule(source, {
    compilerOptions: { module: ts.ModuleKind.CommonJS, target: ts.ScriptTarget.ES2022 },
  }).outputText
  const exports: Record<string, unknown> = {}
  const load = (id: string) => modules[id] ?? require(id)
  new Function('exports', 'require', ...Object.keys(autoImports), js)(
    exports,
    load,
    ...Object.values(autoImports),
  )
  return exports
}

export function loadSfc(file: string, autoImports: Record<string, unknown>): Vue.Component {
  const { descriptor } = parse(read(file), { filename: file })
  const { content } = compileScript(descriptor, { id: file, inlineTemplate: true })
  const component = evaluate(content, autoImports).default
  assert.ok(component, `${file} has no default export`)
  return component as Vue.Component
}

export function loadModule(file: string, autoImports: Record<string, unknown>) {
  return evaluate(read(file), autoImports)
}
