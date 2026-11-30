import { computed, ref } from 'vue'

import { api } from '@/api'
import { pickAccount, type Account } from '@/composables/account'

export interface Org {
  id: string
  name: string
  personal: boolean
  role: string
}

export interface Me {
  user: { id: string; email: string; name: string; platformAdmin: boolean }
  orgs: Org[]
  accounts: Account[]
  docsURL: string
  version: string
  latestVersion: string
}

const STORAGE_KEY = 'obs-org'
const ACCOUNT_KEY = 'obs-account'

function stored(key: string): string | null {
  try {
    return localStorage.getItem(key)
  } catch {
    return null
  }
}

function store(key: string, value: string) {
  try {
    localStorage.setItem(key, value)
  } catch {
    // Storage denied: the choice still applies to this tab.
  }
}

const me = ref<Me | null>(null)
const selectedId = ref<string | null>(stored(STORAGE_KEY))
const selectedAccountId = ref<string | null>(stored(ACCOUNT_KEY))

const activeOrg = computed<Org | null>(() => {
  const orgs = me.value?.orgs ?? []
  return orgs.find((o) => o.id === selectedId.value) ?? orgs.find((o) => o.personal) ?? orgs[0] ?? null
})

const activeAccount = computed<Account | null>(() => (me.value ? pickAccount(me.value, selectedAccountId.value, activeOrg.value?.id) : null))
const orgAccounts = computed(() => (me.value?.accounts ?? []).filter((a) => a.orgId === activeOrg.value?.id))

async function load() {
  me.value = await api<Me>('/api/me')
}

function expire() {
  me.value = null
  location.assign('/login')
}

function selectOrg(id: string) {
  selectedId.value = id
  store(STORAGE_KEY, id)
}

function selectAccount(id: string) {
  selectedAccountId.value = id
  store(ACCOUNT_KEY, id)
  const orgId = me.value?.accounts.find((a) => a.id === id)?.orgId
  if (orgId) selectOrg(orgId)
}

export function useMe() {
  return { me, activeOrg, activeAccount, orgAccounts, load, expire, selectOrg, selectAccount }
}
