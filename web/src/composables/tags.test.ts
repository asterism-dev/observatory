import assert from 'node:assert/strict'
import { test } from 'node:test'

import { tagOwner, tagRowsError, userTags, validTagKey, validTags } from './tags.ts'

test('validTagKey follows the server pattern and reserves obs:', () => {
  for (const k of ['team', 'cost-center', 'a.b:c/d=e+f@g_h', 'x'.repeat(128)]) assert.equal(validTagKey(k), true, k)
  for (const k of ['', 'x'.repeat(129), 'with space', 'ümlaut', 'obs:owner', 'obs:']) assert.equal(validTagKey(k), false, k)
  assert.equal(validTagKey('Obs:x'), true)
})

test('validTags caps count and value length', () => {
  assert.equal(validTags({}), true)
  assert.equal(validTags({ team: 'core', empty: '' }), true)
  assert.equal(validTags({ v: 'ä'.repeat(256) }), true)
  assert.equal(validTags({ v: 'x'.repeat(257) }), false)
  assert.equal(validTags({ 'obs:owner': 'u' }), false)
  assert.equal(validTags(Object.fromEntries(Array.from({ length: 50 }, (_, i) => [`k${i}`, '']))), true)
  assert.equal(validTags(Object.fromEntries(Array.from({ length: 51 }, (_, i) => [`k${i}`, '']))), false)
})

test('tagRowsError names the first problem of editor rows', () => {
  assert.equal(tagRowsError([{ key: 'a', value: '1' }, { key: '', value: '' }]), '')
  assert.equal(tagRowsError([{ key: 'a', value: '1' }, { key: 'a', value: '2' }]), 'duplicate')
  assert.equal(tagRowsError([{ key: 'bad key', value: '' }]), 'key')
  assert.equal(tagRowsError([{ key: '', value: 'orphan' }]), 'key')
  assert.equal(tagRowsError([{ key: 'k', value: 'x'.repeat(257) }]), 'value')
  assert.equal(tagRowsError(Array.from({ length: 51 }, (_, i) => ({ key: `k${i}`, value: '' }))), 'count')
})

test('userTags drops reserved tags, tagOwner reads the owner', () => {
  const tags = { 'obs:owner': 'u1', team: 'core' }
  assert.deepEqual(userTags(tags), { team: 'core' })
  assert.deepEqual(userTags(null), {})
  assert.equal(tagOwner(tags), 'u1')
  assert.equal(tagOwner({}), undefined)
})
