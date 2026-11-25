import { can as canDo } from '@/composables/account'
import { useMe } from '@/composables/useMe'

export function useAccount() {
  const { activeAccount } = useMe()
  return { account: activeAccount, can: (action: string) => canDo(activeAccount.value, action) }
}
