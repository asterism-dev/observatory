<script setup lang="ts">
import { Button, Checkbox, Dialog, Select, type TableColumn } from '@asterism-dev/lumen'
import { computed, ref, watch } from 'vue'
import { useI18n } from 'vue-i18n'

import { api } from '@/api'
import LimitFields, { type Limits } from '@/components/LimitFields.vue'
import RuleEditor from '@/components/RuleEditor.vue'
import { editable, fromEditable, ruleProblem, type EditableRule, type Rule } from '@/composables/rules'
import { memberNames, useAccount } from '@/composables/useAccount'
import { useOrg } from '@/composables/useOrg'
import { Card, DataTable, Section, Tag } from '@/ui'

interface Binding {
  id: string
  userId: string
  builtin?: string
  roleId: string | null
}
interface Share {
  id: string
  grantees: string[]
  rule: Rule
}
interface Named {
  id: string
  name: string
}
interface ShareDraft {
  id: string
  grantees: string[]
  rule: EditableRule
}

const BUILTINS = ['viewer', 'member', 'admin']
const unlimited: Limits = { vcpu: null, ramMb: null, diskGb: null, vmCount: null, snapshotCount: null, imageStorageGb: null }

const { t } = useI18n()
const { account, can } = useAccount()
const { org, can: canOrg } = useOrg()

const bindings = ref<Binding[]>([])
const shares = ref<Share[]>([])
const people = ref<Record<string, string>>({})
const roles = ref<Named[]>([])
const accounts = ref<Named[]>([])
const catalog = ref<string[]>([])
const limits = ref<Limits>({ ...unlimited })
const limitsValid = ref(true)
const newUser = ref<string | null>(null)
const newRole = ref<string | null>(null)
const draft = ref<ShareDraft | null>(null)
const pendingShare = ref<Share | null>(null)
const busy = ref(false)
const error = ref('')
const dialogError = ref('')

const canSetLimits = computed(() => org.value?.id === account.value?.orgId && canOrg('limit:set'))
const roleName = (b: Binding) => (b.builtin ? t(`role.${b.builtin}`) : (roles.value.find((r) => r.id === b.roleId)?.name ?? b.roleId))
const accountName = (id: string) => accounts.value.find((a) => a.id === id)?.name ?? id.slice(0, 8)
const userOptions = computed(() => Object.entries(people.value).map(([value, label]) => ({ value, label })))
const roleOptions = computed(() => [
  ...BUILTINS.map((b) => ({ value: `builtin:${b}`, label: t(`role.${b}`) })),
  ...roles.value.map((r) => ({ value: r.id, label: r.name })),
])
const grantable = computed(() => accounts.value.filter((a) => a.id !== account.value?.id))
const draftInvalid = computed(() => !draft.value?.grantees.length || !!(draft.value && ruleProblem(fromEditable(draft.value.rule))))

const bindingColumns = computed<TableColumn[]>(() => [
  { key: 'userId', label: t('members.name') },
  { key: 'role', label: t('members.role') },
  { key: 'actions', label: '' },
])
const shareColumns = computed<TableColumn[]>(() => [
  { key: 'grantees', label: t('shares.grantees') },
  { key: 'rule', label: t('shares.rule') },
  { key: 'actions', label: '' },
])
const message = (e: unknown) => (e instanceof Error ? e.message : String(e))

async function refresh() {
  const acc = account.value
  if (!acc?.orgId) return
  const base = `/api/accounts/${acc.id}`
  const orgBase = `/api/orgs/${acc.orgId}`
  try {
    const [bs, ss, ns, rs, as, cat, ls] = await Promise.all([
      can('iam:binding:list') ? api<Binding[]>(`${base}/bindings`) : [],
      can('iam:share:list') ? api<Share[]>(`${base}/shares`) : [],
      memberNames(acc.orgId),
      api<(Named & { builtin?: boolean })[]>(`${orgBase}/roles`).catch(() => []),
      api<Named[]>(`${orgBase}/accounts`),
      api<string[]>(`${orgBase}/actions`),
      api<{ accounts: Record<string, Limits> }>(`${orgBase}/limits`).catch(() => null),
    ])
    // Account switched while loading.
    if (acc.id !== account.value?.id) return
    bindings.value = bs
    shares.value = ss
    people.value = ns
    roles.value = rs.filter((r) => !r.builtin)
    accounts.value = as
    catalog.value = cat
    limits.value = ls?.accounts[acc.id] ?? { ...unlimited }
  } catch (e) {
    if (acc.id === account.value?.id) error.value = message(e)
  }
}

async function run(fn: () => Promise<unknown>, onError = error) {
  busy.value = true
  onError.value = ''
  try {
    await fn()
    await refresh()
    return true
  } catch (e) {
    onError.value = message(e)
    return false
  } finally {
    busy.value = false
  }
}

const bind = () =>
  run(async () => {
    const role = newRole.value ?? ''
    const body = role.startsWith('builtin:') ? { userId: newUser.value, builtin: role.slice(8) } : { userId: newUser.value, roleId: role }
    await api(`/api/accounts/${account.value?.id}/bindings`, { method: 'POST', body: JSON.stringify(body) })
    newUser.value = newRole.value = null
  })

const unbind = (b: Binding) => run(() => api(`/api/accounts/${account.value?.id}/bindings/${b.id}`, { method: 'DELETE' }))

const openShare = (s?: Share) => {
  dialogError.value = ''
  draft.value = {
    id: s?.id ?? '',
    grantees: [...(s?.grantees ?? [])],
    rule: editable(s?.rule ?? { effect: 'allow', actions: [], resources: ['obs:*:${account}:*'] }),
  }
}

function toggleGrantee(id: string, on: boolean) {
  if (!draft.value) return
  draft.value.grantees = on ? [...draft.value.grantees, id] : draft.value.grantees.filter((g) => g !== id)
}

async function saveShare() {
  const d = draft.value
  if (!d) return
  const url = `/api/accounts/${account.value?.id}/shares${d.id ? `/${d.id}` : ''}`
  const body = JSON.stringify({ grantees: d.grantees, rule: fromEditable(d.rule) })
  if (await run(() => api(url, { method: d.id ? 'PUT' : 'POST', body }), dialogError)) draft.value = null
}

async function deleteShare() {
  const s = pendingShare.value
  if (s && (await run(() => api(`/api/accounts/${account.value?.id}/shares/${s.id}`, { method: 'DELETE' })))) pendingShare.value = null
}

const saveLimits = () => run(() => api(`/api/accounts/${account.value?.id}/limits`, { method: 'PUT', body: JSON.stringify(limits.value) }))

watch(
  () => account.value?.id,
  () => {
    error.value = ''
    bindings.value = shares.value = []
    draft.value = null
    refresh()
  },
  { immediate: true },
)
</script>

<template>
  <template v-if="account">
    <p v-if="error" role="alert">{{ error }}</p>

    <Section v-if="can('iam:binding:list')" :label="t('bindings.title')" :description="t('bindings.hint')">
      <Card v-if="can('iam:binding:create')">
        <form class="row" @submit.prevent="bind">
          <Select v-model="newUser" :options="userOptions" :placeholder="t('members.name')" :aria-label="t('members.name')" />
          <Select v-model="newRole" :options="roleOptions" :placeholder="t('members.role')" :aria-label="t('members.role')" />
          <Button type="submit" variant="accent" :disabled="busy || !newUser || !newRole">{{ t('roles.bind') }}</Button>
        </form>
      </Card>
      <DataTable :columns="bindingColumns" :rows="bindings" row-key="id">
        <template #cell-userId="{ row }">{{ people[row.userId] ?? row.userId }}</template>
        <template #cell-role="{ row }"><Tag>{{ roleName(row) }}</Tag></template>
        <template #cell-actions="{ row }">
          <Button v-if="can('iam:binding:delete')" variant="danger" size="sm" :disabled="busy" @click="unbind(row)">{{ t('roles.unbind') }}</Button>
        </template>
        <template #empty><span class="muted">{{ t('roles.noBindings') }}</span></template>
      </DataTable>
    </Section>

    <Section v-if="can('iam:share:list')" :label="t('shares.title')" :description="t('shares.hint')">
      <template v-if="can('iam:share:create') && grantable.length" #actions>
        <Button variant="accent" @click="openShare()">{{ t('shares.create') }}</Button>
      </template>
      <DataTable :columns="shareColumns" :rows="shares" row-key="id">
        <template #cell-grantees="{ row }">
          <span class="row"><Tag v-for="g in row.grantees" :key="g">{{ accountName(g) }}</Tag></span>
        </template>
        <template #cell-rule="{ row }">
          <span class="mono">{{ row.rule.effect }} {{ row.rule.actions.join(', ') }} · {{ row.rule.resources.join(', ') }}</span>
          <span v-if="row.rule.conditions?.length" class="muted"> {{ t('shares.conditions', row.rule.conditions.length) }}</span>
        </template>
        <template #cell-actions="{ row }">
          <span class="row">
            <Button v-if="can('iam:share:update')" size="sm" :disabled="busy" @click="openShare(row)">{{ t('roles.edit') }}</Button>
            <Button v-if="can('iam:share:delete')" variant="danger" size="sm" :disabled="busy" @click="pendingShare = row">{{ t('roles.delete') }}</Button>
          </span>
        </template>
        <template #empty><span class="muted">{{ t('shares.empty') }}</span></template>
      </DataTable>
    </Section>

    <Section :label="t('limits.account')" :description="canSetLimits ? undefined : t('limits.accountHint')">
      <Card>
        <LimitFields v-model="limits" v-model:valid="limitsValid" :disabled="!canSetLimits || busy" />
        <p v-if="canSetLimits">
          <Button variant="accent" :disabled="busy || !limitsValid" @click="saveLimits">{{ t('org.save') }}</Button>
        </p>
      </Card>
    </Section>

    <Dialog :open="!!draft" :title="draft?.id ? t('shares.editTitle') : t('shares.create')" @update:open="(o) => !o && !busy && (draft = null)">
      <div v-if="draft" class="fields">
        <span>{{ t('shares.grantees') }}</span>
        <div class="row">
          <Checkbox v-for="a in grantable" :key="a.id" :model-value="draft.grantees.includes(a.id)" @update:model-value="(v) => toggleGrantee(a.id, v === true)">
            {{ a.name }}
          </Checkbox>
        </div>
        <RuleEditor v-model="draft.rule" :catalog="catalog" />
        <p v-if="dialogError" role="alert">{{ dialogError }}</p>
      </div>
      <template #actions>
        <Button :disabled="busy" @click="draft = null">{{ t('profile.cancel') }}</Button>
        <Button variant="accent" :disabled="busy || draftInvalid" @click="saveShare">{{ t('org.save') }}</Button>
      </template>
    </Dialog>

    <Dialog :open="!!pendingShare" :title="t('shares.deleteTitle')" :description="t('shares.deleteBody')" @update:open="(o) => !o && !busy && (pendingShare = null)">
      <template #actions>
        <Button :disabled="busy" @click="pendingShare = null">{{ t('profile.cancel') }}</Button>
        <Button variant="danger" :disabled="busy" @click="deleteShare">{{ t('roles.delete') }}</Button>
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
.fields {
  display: grid;
  gap: 12px;
}
</style>
