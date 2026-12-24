import assert from 'node:assert/strict'
import { readFileSync } from 'node:fs'
import { runInNewContext } from 'node:vm'

let module
let translations
let section
let error
let links
function render(type, props) {
  if (type === 'a') links.push(props)
}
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
  react: { useState: (value) => [value] },
  jsx: { jsx: render, jsxs: render },
  ui: {},
  navigation: { useRouteTab: () => [section] },
  client: { APIError: class extends Error {} },
  query: { useQuery: () => ({ error }), useQueryClient: () => ({}) },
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
  assert.ok(dict.downloadClient.includes('GitHub'))
  assert.deepEqual(Object.keys(dict).sort(), Object.keys(translations.en).sort())
  for (const key of module.routes) assert.ok(dict[key])
  for (const [key, value] of Object.entries(dict)) {
    assert.ok(value.trim())
    const params = (text) => Array.from(text.matchAll(/{{(.*?)}}/g), (m) => m[1]).sort()
    assert.deepEqual(params(value), params(translations.en[key]), key)
  }
}

for (section of module.routes) {
  links = []
  module.component()
  if (section === 'overview' || section === 'devices') {
    assert.equal(links.length, 1)
    assert.equal(links[0].href, 'https://github.com/PaNasMs/drive-client/releases')
    assert.equal(links[0].target, '_blank')
    assert.equal(links[0].rel, 'noopener noreferrer')
  } else {
    assert.equal(links.length, 0)
  }
}
section = 'overview'
error = Object.assign(new sdk.client.APIError(), { status: 403 })
links = []
module.component()
assert.equal(links.length, 0)
