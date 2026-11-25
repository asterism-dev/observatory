import assert from 'node:assert/strict'
import { test } from 'node:test'

import { actionOptions, conditionProblem, editable, fromDraft, fromEditable, parseValues, resourceSuggestions, ruleProblem, toDraft, type Rule } from './rules.ts'

const rule = (over: Partial<Rule> = {}): Rule => ({ effect: 'allow', actions: ['compute:vm:read'], resources: ['obs:compute:${account}:vm/*'], ...over })

test('parseValues splits on commas and newlines and drops blanks', () => {
  assert.deepEqual(parseValues(' a, b\nc ,,\n'), ['a', 'b', 'c'])
  assert.deepEqual(parseValues(''), [])
})

test('drafts round-trip and drop an empty quantifier', () => {
  const c = { op: 'StringEquals', key: 'obs:ResourceTag/team', values: ['core', 'web'], quantifier: 'ForAnyValue' }
  assert.deepEqual(toDraft(c), { op: 'StringEquals', key: 'obs:ResourceTag/team', values: 'core, web', quantifier: 'ForAnyValue' })
  assert.deepEqual(fromDraft(toDraft(c)), c)
  const r = rule({ conditions: [c] })
  assert.deepEqual(fromEditable(editable(r)), r)
  assert.deepEqual(fromEditable(editable(rule())), rule())
  assert.deepEqual(fromDraft({ op: 'Bool', key: 'obs:SecureTransport', values: 'true', quantifier: '' }), { op: 'Bool', key: 'obs:SecureTransport', values: ['true'] })
})

test('conditionProblem mirrors policy.Condition.Validate', () => {
  const ok = [
    { op: 'StringNotLike', key: 'obs:UserEmail', values: ['*@x.io'] },
    { op: 'StringEquals', key: 'obs:RequestTag/env', values: ['prod'], quantifier: 'ForAllValues' },
    { op: 'DateLessThan', key: 'obs:CurrentTime', values: ['2026-12-31T23:00:00Z', '2026-01-01T00:00:00+01:00'] },
    { op: 'NotIpAddress', key: 'obs:SourceIp', values: ['10.0.0.0/8', '192.168.1.1', '2001:db8::/32', '::1'] },
    { op: 'Bool', key: 'obs:SecureTransport', values: ['TRUE', '0', 't'] },
    { op: 'Null', key: 'obs:TagKeys', values: ['false'] },
  ]
  for (const c of ok) assert.equal(conditionProblem(c), null, JSON.stringify(c))
  const bad: [object, string][] = [
    [{ op: 'StringMatches', key: 'obs:UserId', values: ['x'] }, 'operator'],
    [{ op: 'NotNull', key: 'obs:UserId', values: ['true'] }, 'operator'],
    [{ op: 'StringEquals', key: 'obs:UserId', values: ['x'], quantifier: 'ForEach' }, 'quantifier'],
    [{ op: 'StringEquals', key: 'obs:Nope', values: ['x'] }, 'key'],
    [{ op: 'StringEquals', key: 'obs:ResourceTag/', values: ['x'] }, 'key'],
    [{ op: 'StringEquals', key: 'obs:UserId', values: [] }, 'values'],
    [{ op: 'Null', key: 'obs:UserId', values: ['yes'] }, 'value'],
    [{ op: 'DateGreaterThan', key: 'obs:CurrentTime', values: ['2026-12-31'] }, 'value'],
    [{ op: 'IpAddress', key: 'obs:SourceIp', values: ['10.0.0.256'] }, 'value'],
    [{ op: 'IpAddress', key: 'obs:SourceIp', values: ['10.0.0.0/33'] }, 'value'],
    [{ op: 'IpAddress', key: 'obs:SourceIp', values: ['2001:db8::/024'] }, 'value'],
    [{ op: 'Bool', key: 'obs:SecureTransport', values: ['yes'] }, 'value'],
  ]
  for (const [c, code] of bad) assert.equal(conditionProblem(c as never)?.code, code, JSON.stringify(c))
})

test('ruleProblem mirrors policy.Rule.Validate', () => {
  assert.equal(ruleProblem(rule()), null)
  assert.equal(ruleProblem(rule({ effect: 'deny', resources: ['obs:*:*:*', 'obs:iam:${account}:binding/${obs:UserId}'] })), null)
  assert.equal(ruleProblem(rule({ effect: 'maybe' as never }))?.code, 'effect')
  assert.equal(ruleProblem(rule({ actions: [] }))?.code, 'empty')
  assert.equal(ruleProblem(rule({ resources: [] }))?.code, 'empty')
  assert.deepEqual(ruleProblem(rule({ resources: ['obs:compute:vm/*'] })), { code: 'resource', value: 'obs:compute:vm/*' })
  assert.equal(ruleProblem(rule({ resources: ['arn:compute:x:vm/*'] }))?.code, 'resource')
  assert.equal(ruleProblem(rule({ conditions: [{ op: 'Bool', key: 'obs:SecureTransport', values: [] }] }))?.code, 'values')
})

test('resourceSuggestions follow the actions with the ${account} placeholder', () => {
  assert.deepEqual(resourceSuggestions(['compute:vm:read', 'compute:vm:list', 'secrets:*']), [
    'obs:compute:${account}:vm/*',
    'obs:secrets:${account}:*',
    'obs:*:${account}:*',
    'obs:*:*:*',
  ])
  assert.deepEqual(resourceSuggestions(['*']), ['obs:*:${account}:*', 'obs:*:*:*'])
})

test('actionOptions offer wildcards before the catalog', () => {
  assert.deepEqual(actionOptions(['compute:vm:read', 'compute:disk:read', 'iam:binding:list']), [
    '*',
    '*:*:read',
    '*:*:list',
    'compute:*',
    'iam:*',
    'compute:vm:*',
    'compute:disk:*',
    'iam:binding:*',
    'compute:vm:read',
    'compute:disk:read',
    'iam:binding:list',
  ])
})
