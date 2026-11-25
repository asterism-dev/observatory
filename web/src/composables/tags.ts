export type Tags = Record<string, string>
export interface TagRow {
  key: string
  value: string
}

export const MAX_TAGS = 50
export const OWNER_TAG = 'obs:owner'
const keyPattern = /^[a-zA-Z0-9_.:/=+@-]{1,128}$/

// Mirrors the hub's validateTags; obs: keys are reserved for the hub.
export const validTagKey = (k: string) => keyPattern.test(k) && !k.startsWith('obs:')
export const validTagValue = (v: string) => [...v].length <= 256
export const validTags = (tags: Tags) => Object.keys(tags).length <= MAX_TAGS && Object.entries(tags).every(([k, v]) => validTagKey(k) && validTagValue(v))

const filled = (rows: TagRow[]) => rows.filter((r) => r.key || r.value)

export function tagRowsError(rows: TagRow[]): '' | 'count' | 'key' | 'duplicate' | 'value' {
  const used = filled(rows)
  if (used.length > MAX_TAGS) return 'count'
  if (used.some((r) => !validTagKey(r.key))) return 'key'
  if (new Set(used.map((r) => r.key)).size < used.length) return 'duplicate'
  if (used.some((r) => !validTagValue(r.value))) return 'value'
  return ''
}

export const rowsToTags = (rows: TagRow[]): Tags => Object.fromEntries(filled(rows).map((r) => [r.key, r.value]))
export const userTags = (tags: Tags | null | undefined): Tags => Object.fromEntries(Object.entries(tags ?? {}).filter(([k]) => !k.startsWith('obs:')))
export const tagOwner = (tags: Tags | null | undefined) => tags?.[OWNER_TAG]
