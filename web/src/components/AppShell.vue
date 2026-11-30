<script setup lang="ts">
import { Button, List, ListItem } from '@asterism-dev/lumen'
import { Box, Building2, ChartLine, HardDrive, KeyRound, Laptop, Layers, LayoutDashboard, Network, Plug, ScrollText, Server, Wallet } from '@lucide/vue'
import { computed, ref, watch } from 'vue'
import { useI18n } from 'vue-i18n'
import { useRoute, useRouter } from 'vue-router'

import { ApiError } from '@/api'
import CreateOrgDialog from '@/components/CreateOrgDialog.vue'
import UserMenu from '@/components/UserMenu.vue'
import { useCrumbs, type Crumb } from '@/composables/useCrumbs'
import { accountPath } from '@/composables/account'
import { useAccount } from '@/composables/useAccount'
import { useMe, type Org } from '@/composables/useMe'
import { useOrg } from '@/composables/useOrg'
import { DISMISS_KEY, releaseURL, showBanner } from '@/composables/release'
import { useSettingsNav } from '@/composables/useSettingsNav'

const { t } = useI18n()
const route = useRoute()
const router = useRouter()
const { me, activeOrg, activeAccount, selectOrg, selectAccount, load: loadMe } = useMe()
const { org, load: loadOrg } = useOrg()
const { can } = useAccount()
const { orgTabs, accountTabs, platformTabs } = useSettingsNav()
const { extra } = useCrumbs()
const creating = ref(false)

// Admin routes reuse :orgId for orgs the admin need not belong to.
const orgId = computed(() => (route.path.startsWith('/admin/') ? '' : ((route.params.orgId as string | undefined) ?? '')))

const orgError = ref('')

function storedDismissed(): string | null {
  try {
    return localStorage.getItem(DISMISS_KEY)
  } catch {
    return null
  }
}
const dismissed = ref(storedDismissed())
function dismissRelease(tag: string) {
  dismissed.value = tag
  try {
    localStorage.setItem(DISMISS_KEY, tag)
  } catch {
    // Without storage the banner returns on the next load.
  }
}

// Without an org in the route (e.g. /profile) load the active org so the user menu knows its permissions.
watch(
  () => orgId.value || (route.path.startsWith('/admin/') ? '' : (activeOrg.value?.id ?? '')),
  async (id) => {
    orgError.value = ''
    if (!id) return
    if (me.value?.orgs.some((o) => o.id === id)) selectOrg(id)
    try {
      await loadOrg(id)
    } catch (e) {
      if (id !== (orgId.value || activeOrg.value?.id)) return
      if (e instanceof ApiError && (e.status === 403 || e.status === 404)) {
        // Refresh the org list first so the guard's '/' redirect doesn't land on this org again.
        const target = await loadMe().then(() => '/', () => '/profile')
        if (id === (orgId.value || activeOrg.value?.id)) router.replace(target)
      } else orgError.value = e instanceof Error ? e.message : String(e)
    }
  },
  { immediate: true },
)

const onAccountRoute = computed(() => route.path.startsWith('/accounts/'))

function switchAccount(id: string) {
  selectAccount(id)
  // Detail pages belong to the old account, so keep only the list page.
  router.push(accountPath(id, onAccountRoute.value ? (route.path.split('/')[3] ?? 'dashboard') : 'dashboard'))
}

function switchOrg(id: string) {
  if (orgId.value) {
    selectOrg(id)
    return router.push(route.path.replace(orgId.value, id))
  }
  const target = me.value?.accounts.find((a) => a.orgId === id && a.name === 'default') ?? me.value?.accounts.find((a) => a.orgId === id)
  if (target) switchAccount(target.id)
  else {
    selectOrg(id)
    router.push(`/orgs/${id}/settings`)
  }
}

async function onCreated(org: Org) {
  await loadMe()
  switchOrg(org.id)
}

const navGroups = computed(() => {
  const id = activeAccount.value?.id
  const orgPath = activeOrg.value?.id
  if (!id || !orgPath) return []
  const groups = [
    [
      { path: accountPath(id, 'dashboard'), label: t('nav.dashboard'), icon: LayoutDashboard },
      { path: accountPath(id, 'nodes'), label: t('nav.nodes'), icon: Server },
      { path: accountPath(id, 'vms'), label: t('nav.vms'), icon: Box },
      { path: accountPath(id, 'images'), label: t('nav.images'), icon: Layers },
      { path: accountPath(id, 'disks'), label: t('nav.disks'), icon: HardDrive },
      { path: accountPath(id, 'networks'), label: t('nav.networks'), icon: Network },
    ],
    [
      { path: `/orgs/${orgPath}/devices`, label: t('nav.devices'), icon: Laptop },
      { path: accountPath(id, 'env'), label: t('nav.env'), icon: KeyRound },
      { path: accountPath(id, 'integrations'), label: t('nav.integrations'), icon: Plug },
      { path: accountPath(id, 'dashboards'), label: t('nav.dashboards'), icon: ChartLine },
      ...(can('telemetry:logs:read') ? [{ path: accountPath(id, 'logs'), label: t('nav.logs'), icon: ScrollText }] : []),
    ],
  ]
  const settings = [
    ...(accountTabs.value[0] ? [{ path: accountTabs.value[0].path, label: t('nav.accountSettings'), icon: Wallet }] : []),
    ...(orgTabs.value[0] ? [{ path: orgTabs.value[0].path, label: t('nav.orgSettings'), icon: Building2 }] : []),
  ]
  if (settings.length) groups.push(settings)
  return groups
})
const navItems = computed(() => navGroups.value.flat())
const under = (p: string) => route.path === p || route.path.startsWith(p + '/')

const crumbs = computed<Crumb[]>(() => {
  const own = extra.value.path === route.path ? extra.value.crumbs : []
  if (route.path === '/profile') return [{ label: t('nav.profile') }]
  if (route.path.startsWith('/admin/')) {
    const tab = platformTabs.value.find((i) => under(i.path))
    return [{ label: t('nav.platformSettings') }, ...(tab ? [{ label: tab.label, to: tab.path }] : []), ...own]
  }
  const crumbOrgId = orgId.value || (onAccountRoute.value ? (activeAccount.value?.orgId ?? '') : '')
  if (!crumbOrgId || org.value?.id !== crumbOrgId) return []
  const home = me.value?.accounts.find((a) => a.orgId === crumbOrgId)
  const out: Crumb[] = [{ label: org.value.name, to: home ? accountPath(home.id, 'dashboard') : `/orgs/${crumbOrgId}/settings` }]
  if (onAccountRoute.value && activeAccount.value) out.push({ label: activeAccount.value.name, to: accountPath(activeAccount.value.id, 'dashboard') })
  const tab = orgTabs.value.find((i) => under(i.path))
  const accountTab = onAccountRoute.value ? accountTabs.value.find((i) => under(i.path)) : undefined
  const item = navItems.value.find((i) => under(i.path))
  if (tab) out.push({ label: t('nav.orgSettings'), to: `/orgs/${crumbOrgId}/settings` }, { label: tab.label, to: tab.path })
  else if (accountTab) out.push({ label: t('nav.accountSettings'), to: accountTabs.value[0]!.path }, { label: accountTab.label, to: accountTab.path })
  else if (item) out.push({ label: item.label, to: item.path })
  return [...out, ...own]
})

const activePath = computed(() => {
  if (orgTabs.value.some((tab) => under(tab.path))) return orgTabs.value[0]?.path ?? route.path
  if (accountTabs.value.some((tab) => under(tab.path))) return accountTabs.value[0]?.path ?? route.path
  return navItems.value.find((i) => under(i.path))?.path ?? route.path
})
</script>

<template>
  <div class="shell">
    <aside class="side">
      <div class="side__head">{{ t('app.name') }}</div>
      <nav :aria-label="t('nav.label')" class="side__nav">
        <List v-for="(group, i) in navGroups" :key="i" :model-value="activePath" class="side__group" @update:model-value="(p) => p && router.push(p)">
          <ListItem v-for="item in group" :key="item.path" :value="item.path">
            <span class="nav-item"><component :is="item.icon" :size="16" :stroke-width="1.75" />{{ item.label }}</span>
          </ListItem>
        </List>
      </nav>
      <div class="side__spacer" />
      <UserMenu @switch="switchOrg" @switch-account="switchAccount" @create="creating = true" />
      <div v-if="me?.version" class="side__version">
        {{ t('app.name') }} {{ me.version }}
        <a v-if="me.user.platformAdmin && me.latestVersion" :href="releaseURL(me.latestVersion)" target="_blank" rel="noopener">· {{ t('release.update', { latest: me.latestVersion }) }}</a>
      </div>
    </aside>
    <main class="content">
      <header class="topbar">
        <nav class="crumbs" :aria-label="t('nav.breadcrumb')">
          <template v-for="(c, i) in crumbs" :key="i">
            <span v-if="i" class="sep">/</span>
            <router-link v-if="c.to && i < crumbs.length - 1" :to="c.to" :class="{ org: i === 0 }">{{ c.label }}</router-link>
            <span v-else :class="{ org: i === 0, current: i === crumbs.length - 1 }" :aria-current="i === crumbs.length - 1 ? 'page' : undefined">{{ c.label }}</span>
          </template>
        </nav>
      </header>
      <div v-if="me && showBanner(me, dismissed)" role="status" class="release-banner">
        <span>{{ t('release.available', { latest: me.latestVersion, current: me.version }) }}</span>
        <a :href="releaseURL(me.latestVersion)" target="_blank" rel="noopener">{{ t('release.notes') }}</a>
        <span class="release-banner__spacer" />
        <Button size="sm" @click="dismissRelease(me.latestVersion)">{{ t('release.dismiss') }}</Button>
      </div>
      <p v-if="orgError" role="alert" class="org-error">{{ orgError }}</p>
      <slot />
    </main>
    <CreateOrgDialog v-model:open="creating" @created="onCreated" />
  </div>
</template>

<style scoped>
.shell {
  display: flex;
  height: 100%;
}
.side {
  display: flex;
  flex-direction: column;
  gap: 8px;
  width: 240px;
  padding: 12px;
  border-right: 1px solid var(--border);
  background: var(--panel);
}
.side__head {
  padding: 4px 8px 8px;
  font-weight: 600;
}
.side__spacer {
  flex: 1;
}
.side__version {
  padding: 0 8px;
  font-size: 0.75rem;
  color: var(--muted);
}
.nav-item {
  display: flex;
  align-items: center;
  gap: 8px;
}
.topbar {
  display: flex;
  align-items: center;
  min-height: 52px;
  padding: 0 var(--page-x);
  border-bottom: 1px solid var(--border);
}
.org-error {
  margin: 16px var(--page-x) 0;
}
.release-banner {
  display: flex;
  flex-wrap: wrap;
  align-items: center;
  gap: 8px 12px;
  padding: 8px var(--page-x);
  border-bottom: 1px solid var(--border);
  background: var(--panel);
}
.release-banner__spacer {
  flex: 1;
}
.side__nav {
  display: grid;
}
.side__group + .side__group {
  margin-top: 8px;
  padding-top: 8px;
  border-top: 1px solid var(--border);
}
.crumbs {
  display: flex;
  flex-wrap: wrap;
  align-items: baseline;
  gap: 4px 10px;
  min-width: 0;
}
.crumbs a {
  color: var(--muted);
  text-decoration: none;
}
.crumbs a:hover {
  color: var(--text);
}
.org {
  font-family: var(--font-mono, ui-monospace, monospace);
  font-size: 0.7rem;
  letter-spacing: 0.08em;
  text-transform: uppercase;
}
.sep {
  color: var(--muted);
  opacity: 0.6;
}
.current {
  color: var(--text);
}
.content {
  flex: 1;
  min-width: 0;
  overflow: auto;
}
@media (max-width: 767.98px) {
  .shell {
    flex-direction: column;
  }
  .side {
    width: auto;
    border-right: 0;
    border-bottom: 1px solid var(--border);
  }
  .side__spacer {
    display: none;
  }
}
</style>
