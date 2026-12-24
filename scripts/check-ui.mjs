import assert from 'node:assert/strict'
import { readFileSync } from 'node:fs'
import { runInNewContext } from 'node:vm'

let module
let translations
const sdk = {
  runtime: {
    registerModule: (value) => {
      module = value
    },
  },
  i18n: {
    registerTranslations: (id, value) => {
      assert.equal(id, 'drive')
      translations = value
    },
    translator: () => (key) => key,
  },
  react: {},
  jsx: {},
  ui: {},
  navigation: {},
  client: {},
  query: {},
  dialog: {},
  router: {},
}
runInNewContext(readFileSync('dist/ui/index.js', 'utf8'), { PaNasMsSDK: sdk })
assert.ok(readFileSync('dist/ui/index.css').length)
assert.equal(module.id, 'drive')
assert.equal(module.path, '/drive')
assert.equal(typeof module.component, 'function')
assert.equal(module.memberAccess, true)
assert.deepEqual([...module.routes], ['overview', 'folders', 'devices', 'versions', 'activity', 'settings'])
for (const lang of ['en', 'ru', 'uk']) {
  const dict = translations[lang]
  assert.deepEqual(Object.keys(dict).sort(), Object.keys(translations.en).sort())
  for (const key of module.routes) assert.ok(dict[key])
  for (const [key, value] of Object.entries(dict)) {
    assert.ok(value.trim())
    const params = (text) => Array.from(text.matchAll(/{{(.*?)}}/g), (m) => m[1]).sort()
    assert.deepEqual(params(value), params(translations.en[key]), key)
  }
}
