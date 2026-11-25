export type Effect = 'allow' | 'deny'
export interface Condition {
  op: string
  key: string
  values: string[]
  quantifier?: string
}
export interface Rule {
  effect: Effect
  actions: string[]
  resources: string[]
  conditions?: Condition[]
}
// The editor keeps values as typed text so commas being typed survive.
export interface ConditionDraft {
  op: string
  key: string
  values: string
  quantifier: string
}
export type EditableRule = Omit<Rule, 'conditions'> & { conditions: ConditionDraft[] }
export interface RuleProblem {
  code: 'effect' | 'empty' | 'resource' | 'operator' | 'quantifier' | 'key' | 'values' | 'value'
  value?: string
}

// Mirrors internal/policy/condition.go.
export const OPERATORS = ['StringEquals', 'StringNotEquals', 'StringLike', 'StringNotLike', 'DateLessThan', 'DateGreaterThan', 'IpAddress', 'NotIpAddress', 'Bool', 'Null']
export const CONDITION_KEYS = [
  'obs:CurrentTime', 'obs:SourceIp', 'obs:SecureTransport', 'obs:UserId', 'obs:UserEmail',
  'obs:CallerAccount', 'obs:ResourceAccount', 'obs:CreatedBy', 'obs:TagKeys', 'obs:ResourceTag/', 'obs:RequestTag/',
]
export const QUANTIFIERS = ['ForAnyValue', 'ForAllValues']
const TAG_PREFIXES = ['obs:ResourceTag/', 'obs:RequestTag/']
const PLACEHOLDERS = /\$\{(obs:UserId|obs:UserEmail|account)\}/g

export const parseValues = (s: string) => s.split(/[,\n]/).map((v) => v.trim()).filter(Boolean)

export const toDraft = (c: Condition): ConditionDraft => ({ op: c.op, key: c.key, values: c.values.join(', '), quantifier: c.quantifier ?? '' })

export function fromDraft(d: ConditionDraft): Condition {
  const c: Condition = { op: d.op, key: d.key, values: parseValues(d.values) }
  if (d.quantifier) c.quantifier = d.quantifier
  return c
}

export const editable = (r: Rule): EditableRule => ({ effect: r.effect, actions: [...r.actions], resources: [...r.resources], conditions: (r.conditions ?? []).map(toDraft) })

export function fromEditable(r: EditableRule): Rule {
  const out: Rule = { effect: r.effect, actions: [...r.actions], resources: [...r.resources] }
  if (r.conditions.length) out.conditions = r.conditions.map(fromDraft)
  return out
}

const validKey = (k: string) => {
  const prefix = TAG_PREFIXES.find((p) => k.startsWith(p))
  return prefix ? k.length > prefix.length : CONDITION_KEYS.includes(k) && !TAG_PREFIXES.includes(k)
}

const octet = '(25[0-5]|2[0-4]\\d|1\\d\\d|[1-9]?\\d)'
const ipv4 = new RegExp(`^${octet}(\\.${octet}){3}$`)

function validIp(v: string) {
  const [addr = '', bits, ...rest] = v.split('/')
  if (rest.length) return false
  let max = 32
  if (!ipv4.test(addr)) {
    if (!addr.includes(':')) return false
    try {
      new URL(`http://[${addr}]`)
    } catch {
      return false
    }
    max = 128
  }
  return bits === undefined || (/^(0|[1-9]\d{0,2})$/.test(bits) && Number(bits) <= max)
}

const rfc3339 = /^\d{4}-\d{2}-\d{2}T\d{2}:\d{2}:\d{2}(\.\d+)?(Z|[+-]\d{2}:\d{2})$/
const BOOLS = ['1', 't', 'T', 'TRUE', 'true', 'True', '0', 'f', 'F', 'FALSE', 'false', 'False']

function validValue(base: string, v: string) {
  switch (base) {
    case 'Null':
      return v === 'true' || v === 'false'
    case 'DateLessThan':
    case 'DateGreaterThan':
      return rfc3339.test(v) && !Number.isNaN(Date.parse(v))
    case 'IpAddress':
      return validIp(v)
    case 'Bool':
      return BOOLS.includes(v)
  }
  return true
}

export function conditionProblem(c: Condition): RuleProblem | null {
  const base = { StringNotEquals: 'StringEquals', StringNotLike: 'StringLike', NotIpAddress: 'IpAddress' }[c.op] ?? c.op
  if (!OPERATORS.includes(c.op)) return { code: 'operator', value: c.op }
  if (c.quantifier && !QUANTIFIERS.includes(c.quantifier)) return { code: 'quantifier', value: c.quantifier }
  if (!validKey(c.key)) return { code: 'key', value: c.key }
  if (!c.values.length) return { code: 'values' }
  const bad = c.values.find((v) => !validValue(base, v))
  return bad === undefined ? null : { code: 'value', value: bad }
}

// Mirrors policy.Rule.Validate.
export function ruleProblem(r: Rule): RuleProblem | null {
  if (r.effect !== 'allow' && r.effect !== 'deny') return { code: 'effect', value: r.effect }
  if (!r.actions.length || !r.resources.length) return { code: 'empty' }
  for (const p of r.resources) {
    const parts = p.replace(PLACEHOLDERS, 'v').split(':')
    if (parts.length !== 4 || parts[0] !== 'obs') return { code: 'resource', value: p }
  }
  for (const c of r.conditions ?? []) {
    const problem = conditionProblem(c)
    if (problem) return problem
  }
  return null
}

// Patterns in the rule's own account for its actions' services and types, then the broad ones.
export function resourceSuggestions(actions: string[]) {
  const out = actions.map((a) => {
    const [svc, type] = a.split(':')
    if (!svc || svc === '*') return ''
    return type && type !== '*' ? `obs:${svc}:\${account}:${type}/*` : `obs:${svc}:\${account}:*`
  })
  return [...new Set([...out.filter(Boolean), 'obs:*:${account}:*', 'obs:*:*:*'])]
}

export function actionOptions(catalog: string[]) {
  const services = catalog.map((a) => `${a.split(':')[0]}:*`)
  const types = catalog.map((a) => `${a.split(':').slice(0, 2).join(':')}:*`)
  return [...new Set(['*', '*:*:read', '*:*:list', ...services, ...types, ...catalog])]
}
