import { createRouter, createWebHistory } from 'vue-router'

import { ApiError } from '@/api'
import { accountPath } from '@/composables/account'
import { useMe } from '@/composables/useMe'
import AdminAuditView from '@/views/AdminAuditView.vue'
import DashboardDetailView from '@/views/DashboardDetailView.vue'
import DashboardsView from '@/views/DashboardsView.vue'
import DashboardView from '@/views/DashboardView.vue'
import DisksView from '@/views/DisksView.vue'
import DevicesView from '@/views/DevicesView.vue'
import NetworksView from '@/views/NetworksView.vue'
import EnvView from '@/views/EnvView.vue'
import ImageDetailView from '@/views/ImageDetailView.vue'
import ImagesView from '@/views/ImagesView.vue'
import IntegrationDetailView from '@/views/IntegrationDetailView.vue'
import IntegrationsView from '@/views/IntegrationsView.vue'
import NodeDetailView from '@/views/NodeDetailView.vue'
import NodesView from '@/views/NodesView.vue'
import AdminOrgsView from '@/views/admin/AdminOrgsView.vue'
import AdminOrgView from '@/views/admin/AdminOrgView.vue'
import PlatformSettingsLayout from '@/views/admin/PlatformSettingsLayout.vue'
import AdminRegistryView from '@/views/admin/AdminRegistryView.vue'
import AdminUsersView from '@/views/admin/AdminUsersView.vue'
import LogGroupView from '@/views/LogGroupView.vue'
import LogsView from '@/views/LogsView.vue'
import LoginView from '@/views/LoginView.vue'
import InviteView from '@/views/InviteView.vue'
import AccountSettingsLayout from '@/views/account/AccountSettingsLayout.vue'
import AccountSettingsView from '@/views/account/AccountSettingsView.vue'
import BuilderVMsView from '@/views/account/BuilderVMsView.vue'
import TelemetryTokensView from '@/views/account/TelemetryTokensView.vue'
import AccountsView from '@/views/org/AccountsView.vue'
import OrgAuditView from '@/views/org/OrgAuditView.vue'
import LimitsView from '@/views/org/LimitsView.vue'
import RoleEditorView from '@/views/org/RoleEditorView.vue'
import RolesView from '@/views/org/RolesView.vue'
import MembersView from '@/views/org/MembersView.vue'
import OrgSettingsLayout from '@/views/org/OrgSettingsLayout.vue'
import OrgSettingsView from '@/views/org/OrgSettingsView.vue'
import ProfileView from '@/views/ProfileView.vue'
import VMDetailView from '@/views/VMDetailView.vue'
import VMsView from '@/views/VMsView.vue'

declare module 'vue-router' {
  interface RouteMeta {
    title?: string
  }
}

export const router = createRouter({
  history: createWebHistory(),
  routes: [
    { path: '/', component: { render: () => null } },
    { path: '/login', component: LoginView, meta: { public: true } },
    { path: '/profile', component: ProfileView },
    { path: '/accounts/:accountId/dashboard', component: DashboardView, meta: { title: 'nav.dashboard' } },
    { path: '/accounts/:accountId/nodes', component: NodesView, meta: { title: 'nav.nodes' } },
    { path: '/accounts/:accountId/nodes/:nodeId', component: NodeDetailView },
    { path: '/accounts/:accountId/vms', component: VMsView, meta: { title: 'nav.vms' } },
    { path: '/accounts/:accountId/vms/:vmId', component: VMDetailView },
    { path: '/accounts/:accountId/disks', component: DisksView, meta: { title: 'nav.disks' } },
    { path: '/accounts/:accountId/networks', component: NetworksView, meta: { title: 'nav.networks' } },
    { path: '/orgs/:orgId/devices', component: DevicesView, meta: { title: 'nav.devices' } },
    { path: '/accounts/:accountId/env', component: EnvView, meta: { title: 'nav.env' } },
    { path: '/accounts/:accountId/images', component: ImagesView, meta: { title: 'nav.images' } },
    { path: '/accounts/:accountId/images/:imageId', component: ImageDetailView },
    { path: '/accounts/:accountId/integrations', component: IntegrationsView, meta: { title: 'nav.integrations' } },
    { path: '/accounts/:accountId/integrations/:id', component: IntegrationDetailView },
    { path: '/accounts/:accountId/dashboards', component: DashboardsView, meta: { title: 'nav.dashboards' } },
    { path: '/accounts/:accountId/dashboards/:dashboardId', component: DashboardDetailView },
    { path: '/accounts/:accountId/logs', component: LogsView, meta: { title: 'nav.logs' } },
    { path: '/accounts/:accountId/logs/:kind/:id', component: LogGroupView },
    {
      path: '/orgs/:orgId',
      component: OrgSettingsLayout,
      children: [
        { path: 'settings', component: OrgSettingsView },
        { path: 'members', component: MembersView },
        { path: 'accounts', component: AccountsView },
        { path: 'roles', component: RolesView },
        { path: 'roles/:roleId', component: RoleEditorView },
        { path: 'limits', component: LimitsView },
        { path: 'audit', component: OrgAuditView },
      ],
    },
    {
      path: '/accounts/:accountId',
      component: AccountSettingsLayout,
      children: [
        { path: 'settings', component: AccountSettingsView },
        { path: 'telemetry', component: TelemetryTokensView },
        { path: 'builders', component: BuilderVMsView },
      ],
    },
    { path: '/invite/:token', component: InviteView },
    {
      path: '/admin',
      component: PlatformSettingsLayout,
      meta: { platformAdmin: true },
      children: [
        { path: 'orgs', component: AdminOrgsView },
        { path: 'orgs/:orgId', component: AdminOrgView },
        { path: 'users', component: AdminUsersView },
        { path: 'audit', component: AdminAuditView },
        { path: 'registry', component: AdminRegistryView },
      ],
    },
  ],
})

router.beforeEach(async (to) => {
  if (to.meta.public) return true
  const { me, activeAccount, selectAccount, load } = useMe()
  if (!me.value) {
    try {
      await load()
    } catch (e) {
      if (e instanceof ApiError && e.status === 401) {
        return { path: '/login', query: { redirect: to.fullPath } }
      }
      throw e
    }
  }
  if (to.path === '/') return activeAccount.value ? accountPath(activeAccount.value.id, 'dashboard') : '/profile'
  const accountId = to.params.accountId as string | undefined
  if (accountId) {
    if (!me.value?.accounts.some((a) => a.id === accountId)) return '/'
    selectAccount(accountId)
  }
  if (to.meta.platformAdmin && !me.value?.user.platformAdmin) return '/profile'
  return true
})
