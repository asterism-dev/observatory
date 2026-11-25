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

export function pickAccount(me: MeLike, stored: string | null): Account | null {
  const found = me.accounts.find((a) => a.id === stored)
  if (found) return found
  const personal = me.orgs.find((o) => o.personal)
  return me.accounts.find((a) => a.orgId === personal?.id && a.name === 'default') ?? me.accounts[0] ?? null
}

export const accountPath = (id: string, rest: string) => `/accounts/${id}/${rest.replace(/^\//, '')}`

export const can = (account: Account | null | undefined, action: string) => !!account?.permissions.includes(action)
