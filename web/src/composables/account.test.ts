import assert from 'node:assert/strict'
import { test } from 'node:test'

import { accountPath, can, pickAccount, type Account } from './account.ts'

const acc = (id: string, orgId: string, name = 'default', permissions: string[] = []): Account => ({ id, orgId, name, platform: false, role: 'member', permissions })
const me = {
  orgs: [
    { id: 'o1', personal: false },
    { id: 'o2', personal: true },
  ],
  accounts: [acc('a1', 'o1'), acc('a2', 'o2'), acc('a3', 'o2', 'extra')],
}

test('pickAccount prefers the stored account', () => {
  assert.equal(pickAccount(me, 'a3')?.id, 'a3')
})

test('pickAccount falls back to the personal org default', () => {
  assert.equal(pickAccount(me, null)?.id, 'a2')
  assert.equal(pickAccount(me, 'gone')?.id, 'a2')
})

test('pickAccount falls back to any account, then null', () => {
  assert.equal(pickAccount({ orgs: [], accounts: [acc('a1', 'o1')] }, null)?.id, 'a1')
  assert.equal(pickAccount({ orgs: [], accounts: [] }, null), null)
})

test('accountPath builds account-scoped paths', () => {
  assert.equal(accountPath('a1', 'vms'), '/accounts/a1/vms')
  assert.equal(accountPath('a1', '/vms/x'), '/accounts/a1/vms/x')
})

test('can reads permissions', () => {
  const a = acc('a1', 'o1', 'default', ['compute:vm:create'])
  assert.equal(can(a, 'compute:vm:create'), true)
  assert.equal(can(a, 'compute:vm:delete'), false)
  assert.equal(can(null, 'compute:vm:create'), false)
})

test('pickAccount stays within the given org', () => {
  assert.equal(pickAccount(me, 'a1', 'o2')?.id, 'a2')
  assert.equal(pickAccount(me, 'a3', 'o2')?.id, 'a3')
  assert.equal(pickAccount(me, 'a1', 'o1')?.id, 'a1')
  const noDefault = { orgs: me.orgs, accounts: [acc('x1', 'o1', 'other'), acc('x2', 'o1', 'more')] }
  assert.equal(pickAccount(noDefault, null, 'o1')?.id, 'x1')
  assert.equal(pickAccount(me, 'a1', 'empty-org'), null)
})
