export interface Account {
  id: string
  orgId: string
  name: string
  platform: boolean
  role: 'admin' | 'member' | 'viewer' | 'custom'
  permissions: string[]
}

interface MeLike {
  orgs: { id: string; personal: boolean }[]
  accounts: Account[]
}

export function pickAccount(me: MeLike, stored: string | null, orgId?: string): Account | null {
  const pool = orgId === undefined ? me.accounts : me.accounts.filter((a) => a.orgId === orgId)
  const found = pool.find((a) => a.id === stored)
  if (found) return found
  const home = orgId ?? me.orgs.find((o) => o.personal)?.id
  return pool.find((a) => a.orgId === home && a.name === 'default') ?? pool[0] ?? null
}

export const accountPath = (id: string, rest: string) => `/accounts/${id}/${rest.replace(/^\//, '')}`

export const can = (account: Account | null | undefined, action: string) => !!account?.permissions.includes(action)
