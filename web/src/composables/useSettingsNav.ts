import { computed } from 'vue'
import { useI18n } from 'vue-i18n'

import { accountPath, can as canInAccount } from '@/composables/account'
import { useMe } from '@/composables/useMe'
import { useOrg } from '@/composables/useOrg'

export interface NavTab {
  path: string
  label: string
}

// A null action means every org member sees the tab.
const ORG_TABS = [
  { segment: 'settings', action: 'org:update', label: 'nav.general' },
  { segment: 'members', action: 'member:read', label: 'nav.members' },
  { segment: 'accounts', action: null, label: 'nav.accounts' },
  { segment: 'roles', action: 'role:read', label: 'nav.roles' },
  { segment: 'limits', action: 'limit:read', label: 'nav.limits' },
  { segment: 'audit', action: 'audit:read', label: 'nav.orgAudit' },
] as const

const ACCOUNT_TABS = [
  { segment: 'settings', action: 'iam:binding:list', label: 'nav.access' },
  { segment: 'telemetry', action: 'telemetry:token:list', label: 'nav.telemetry' },
  { segment: 'builders', action: null, label: 'nav.builders' },
] as const

export function useSettingsNav() {
  const { t } = useI18n()
  const { me, activeAccount } = useMe()
  const { org, can } = useOrg()

  const orgTabs = computed<NavTab[]>(() => {
    const id = org.value?.id
    if (!id) return []
    return ORG_TABS.filter((tab) => !tab.action || can(tab.action)).map((tab) => ({
      path: `/orgs/${id}/${tab.segment}`,
      label: t(tab.label),
    }))
  })

  const accountTabs = computed<NavTab[]>(() => {
    const acc = activeAccount.value
    if (!acc || acc.platform) return []
    // Builder VMs are for account admins (org owners and admins included), not a grantable permission.
    return ACCOUNT_TABS.filter((tab) => (tab.action ? canInAccount(acc, tab.action) : acc.role === 'admin')).map((tab) => ({
      path: accountPath(acc.id, tab.segment),
      label: t(tab.label),
    }))
  })

  const platformTabs = computed<NavTab[]>(() =>
    me.value?.user.platformAdmin
      ? [
          { path: '/admin/orgs', label: t('nav.adminOrgs') },
          { path: '/admin/users', label: t('nav.adminUsers') },
          { path: '/admin/audit', label: t('nav.audit') },
          { path: '/admin/registry', label: t('nav.adminRegistry') },
        ]
      : [],
  )

  return { orgTabs, accountTabs, platformTabs }
}
