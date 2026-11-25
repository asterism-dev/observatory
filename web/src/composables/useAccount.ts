import { api } from '@/api'
import { can as canDo } from '@/composables/account'
import { useMe } from '@/composables/useMe'

export function useAccount() {
  const { activeAccount } = useMe()
  return { account: activeAccount, can: (action: string) => canDo(activeAccount.value, action) }
}

export const memberNames = (orgId: string): Promise<Record<string, string>> =>
  api<{ id: string; name: string; email: string }[]>(`/api/orgs/${orgId}/members`).then(
    (ms) => Object.fromEntries(ms.map((m) => [m.id, m.name || m.email])),
    () => ({}),
  )
