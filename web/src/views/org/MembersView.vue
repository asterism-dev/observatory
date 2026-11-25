<script setup lang="ts">
import { Button, Dialog, Select, TextInput, type TableColumn } from '@asterism-dev/lumen'
import { computed, ref, watch } from 'vue'
import { useI18n } from 'vue-i18n'
import { useRouter } from 'vue-router'

import { api } from '@/api'
import { useMe } from '@/composables/useMe'
import { useOrg } from '@/composables/useOrg'
import { Card, DataTable, Section, Tag } from '@/ui'

interface Member {
  id: string
  email: string
  name: string
  role: string
  joinedAt: string
}
interface InviteBinding {
  account: string
  builtin?: string
  roleId?: string
}
interface Invite {
  id: string
  role: string
  bindings: InviteBinding[]
  expiresAt: string
}
interface Named {
  id: string
  name: string
}

const { t, d } = useI18n()
const router = useRouter()
const { me, load: loadMe } = useMe()
const { org, can, reload } = useOrg()

const members = ref<Member[]>([])
const invites = ref<Invite[]>([])
const pending = ref<Member | null>(null)
const inviteRole = ref('member')
const inviteBindings = ref<InviteBinding[]>([])
const bindAccount = ref<string | null>(null)
const bindRole = ref<string | null>(null)
const accounts = ref<Named[]>([])
const customRoles = ref<Named[]>([])
const link = ref('')
const linkBox = ref<HTMLElement | null>(null)
const copied = ref(false)
const busy = ref(false)
const error = ref('')

const canInvite = computed(() => can('member:invite') && !org.value?.personal)
const roleOptions = computed(() =>
  (can('member:set-role') ? ['member', 'admin', 'owner'] : ['member']).map((r) => ({ value: r, label: t(`role.${r}`) })),
)
const isSelf = (m: Member) => m.id === me.value?.user.id
const accountOptions = computed(() => accounts.value.map((a) => ({ value: a.id, label: a.name })))
const bindRoleOptions = computed(() => [
  ...['viewer', 'member', 'admin'].map((b) => ({ value: `builtin:${b}`, label: t(`role.${b}`) })),
  ...customRoles.value.map((r) => ({ value: r.id, label: r.name })),
])
const bindingLabel = (b: InviteBinding) =>
  `${accounts.value.find((a) => a.id === b.account)?.name ?? b.account.slice(0, 8)}: ${b.builtin ? t(`role.${b.builtin}`) : (customRoles.value.find((r) => r.id === b.roleId)?.name ?? b.roleId)}`

function addBinding() {
  const role = bindRole.value ?? ''
  const b: InviteBinding = role.startsWith('builtin:') ? { account: bindAccount.value!, builtin: role.slice(8) } : { account: bindAccount.value!, roleId: role }
  if (!inviteBindings.value.some((x) => JSON.stringify(x) === JSON.stringify(b))) inviteBindings.value.push(b)
  bindAccount.value = bindRole.value = null
}

const columns = computed<TableColumn[]>(() => [
  { key: 'name', label: t('members.name') },
  { key: 'email', label: t('members.email') },
  { key: 'role', label: t('members.role') },
  { key: 'joinedAt', label: t('members.joined') },
  { key: 'actions', label: '' },
])
const inviteColumns = computed<TableColumn[]>(() => [
  { key: 'role', label: t('members.role') },
  { key: 'bindings', label: t('members.bindings') },
  { key: 'expiresAt', label: t('members.expires') },
  { key: 'actions', label: '' },
])

const fmt = (v: string) => d(new Date(v), { dateStyle: 'short', timeStyle: 'short' })
const message = (e: unknown) => (e instanceof Error ? e.message : String(e))

async function refresh() {
  if (!org.value) return
  const id = org.value.id
  const base = `/api/orgs/${id}`
  try {
    const ms = await api<Member[]>(`${base}/members`)
    const [invs, as, rs] = canInvite.value
      ? await Promise.all([
          api<Invite[]>(`${base}/invites`),
          api<Named[]>(`${base}/accounts`),
          api<(Named & { builtin?: boolean })[]>(`${base}/roles`),
        ])
      : [[], [], []]
    // Org switched while loading.
    if (id !== org.value?.id) return
    members.value = ms
    invites.value = invs
    accounts.value = as
    customRoles.value = rs.filter((r) => !r.builtin)
  } catch (e) {
    if (id === org.value?.id) error.value = message(e)
  }
}

async function refreshAfterChange(self: boolean) {
  try {
    if (self) await loadMe()
  } catch (e) {
    error.value = message(e)
  }
  await reload()
  await refresh()
}

async function run(fn: () => Promise<unknown>) {
  busy.value = true
  error.value = ''
  try {
    await fn()
  } catch (e) {
    error.value = message(e)
  } finally {
    busy.value = false
  }
}

const memberUrl = (m: Member) => `/api/orgs/${org.value?.id}/members/${m.id}`

const setRole = (m: Member, role: string) =>
  run(async () => {
    await api(memberUrl(m), { method: 'PATCH', body: JSON.stringify({ role }) })
    await refreshAfterChange(isSelf(m))
  })

function remove() {
  const m = pending.value
  if (!m) return
  return run(async () => {
    await api(memberUrl(m), { method: 'DELETE' })
    pending.value = null
    if (isSelf(m)) {
      await loadMe()
      await router.push('/')
    } else await refreshAfterChange(false)
  })
}

const createInvite = () =>
  run(async () => {
    const res = await api<{ url: string }>(`/api/orgs/${org.value?.id}/invites`, {
      method: 'POST',
      body: JSON.stringify({ role: inviteRole.value, bindings: inviteBindings.value }),
    })
    inviteBindings.value = []
    link.value = res.url
    copied.value = false
    await refresh()
  })

const revokeInvite = (i: Invite) =>
  run(async () => {
    await api(`/api/orgs/${org.value?.id}/invites/${i.id}`, { method: 'DELETE' })
    await refresh()
  })

async function copyLink() {
  try {
    await navigator.clipboard.writeText(link.value)
    copied.value = true
  } catch {
    // Clipboard blocked (e.g. insecure context): select the text so the user can copy it.
    linkBox.value?.querySelector('input')?.select()
  }
}

watch(
  () => org.value?.id,
  () => {
    link.value = error.value = ''
    members.value = invites.value = []
    inviteBindings.value = []
    refresh()
  },
  { immediate: true },
)
</script>

<template>
  <template v-if="org">
    <p v-if="error" role="alert">{{ error }}</p>
    <Section :label="t('nav.members')">
      <DataTable :columns="columns" :rows="members" row-key="id">
        <template #cell-role="{ row }">
          <Select
            v-if="can('member:set-role')"
            :model-value="row.role"
            :options="roleOptions"
            :disabled="busy"
            :aria-label="t('members.role')"
            @update:model-value="(r) => r !== row.role && setRole(row, String(r))"
          />
          <Tag v-else>{{ t(`role.${row.role}`) }}</Tag>
        </template>
        <template #cell-joinedAt="{ row }">{{ fmt(row.joinedAt) }}</template>
        <template #cell-actions="{ row }">
          <Button
            v-if="isSelf(row) ? !org.personal : can('member:remove')"
            variant="danger"
            size="sm"
            @click="pending = row"
          >
            {{ isSelf(row) ? t('members.leave') : t('members.remove') }}
          </Button>
        </template>
      </DataTable>
    </Section>

    <Section v-if="canInvite" :label="t('members.invitations')">
      <Card>
        <div class="row">
          <Select v-model="inviteRole" :options="roleOptions" :aria-label="t('members.role')" />
          <Button variant="accent" :disabled="busy" @click="createInvite">{{ t('members.invite') }}</Button>
        </div>
        <span class="muted">{{ t('members.bindingsHint') }}</span>
        <div class="row">
          <Select v-model="bindAccount" :options="accountOptions" :placeholder="t('nav.accounts')" :aria-label="t('nav.accounts')" />
          <Select v-model="bindRole" :options="bindRoleOptions" :placeholder="t('members.role')" :aria-label="t('members.accountRole')" />
          <Button :disabled="!bindAccount || !bindRole" @click="addBinding">{{ t('members.addBinding') }}</Button>
        </div>
        <div v-if="inviteBindings.length" class="row">
          <Tag v-for="(b, i) in inviteBindings" :key="i">
            {{ bindingLabel(b) }}
            <button type="button" class="chip-x" :aria-label="t('rules.remove', { value: bindingLabel(b) })" @click="inviteBindings.splice(i, 1)">x</button>
          </Tag>
        </div>
        <div v-if="link" ref="linkBox" class="link">
          <span class="muted">{{ t('members.linkOnce') }}</span>
          <div class="row">
            <TextInput :model-value="link" :aria-label="t('members.link')" readonly @focus="($event.target as HTMLInputElement).select()" />
            <Button @click="copyLink">{{ copied ? t('members.copied') : t('members.copy') }}</Button>
          </div>
        </div>
      </Card>
      <DataTable :columns="inviteColumns" :rows="invites" row-key="id">
        <template #cell-role="{ row }"><Tag>{{ t(`role.${row.role}`) }}</Tag></template>
        <template #cell-bindings="{ row }">
          <span class="row"><Tag v-for="(b, i) in row.bindings ?? []" :key="i">{{ bindingLabel(b) }}</Tag></span>
        </template>
        <template #cell-expiresAt="{ row }">{{ fmt(row.expiresAt) }}</template>
        <template #cell-actions="{ row }">
          <Button variant="danger" size="sm" :disabled="busy" @click="revokeInvite(row)">{{ t('profile.revoke') }}</Button>
        </template>
      </DataTable>
    </Section>

    <Dialog
      :open="!!pending"
      :title="pending && isSelf(pending) ? t('members.leaveTitle') : t('members.removeTitle')"
      :description="pending && isSelf(pending) ? t('members.leaveBody') : t('members.removeBody', { name: pending?.name || pending?.email })"
      @update:open="(o) => !o && !busy && (pending = null)"
    >
      <p v-if="error" role="alert">{{ error }}</p>
      <template #actions>
        <Button :disabled="busy" @click="pending = null">{{ t('profile.cancel') }}</Button>
        <Button variant="danger" :disabled="busy" @click="remove">
          {{ pending && isSelf(pending) ? t('members.leave') : t('members.remove') }}
        </Button>
      </template>
    </Dialog>
  </template>
</template>

<style scoped>
.row {
  display: flex;
  flex-wrap: wrap;
  align-items: center;
  gap: 8px;
}
.chip-x {
  padding: 0 0 0 4px;
  border: 0;
  background: none;
  color: inherit;
  cursor: pointer;
}
.link {
  display: grid;
  gap: 6px;
}
</style>
