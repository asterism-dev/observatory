<script setup lang="ts">
import { Button, Dialog, TextInput, type TableColumn } from '@asterism-dev/lumen'
import { computed, ref, watch } from 'vue'
import { useI18n } from 'vue-i18n'

import { api } from '@/api'
import { accountPath } from '@/composables/account'
import { useMe } from '@/composables/useMe'
import { useOrg } from '@/composables/useOrg'
import { Card, DataTable, Section, Tag } from '@/ui'

interface OrgAccount {
  id: string
  name: string
}

// Mirrors the hub's account name rule (the image name rule).
const NAME = /^[a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?$/

const { t } = useI18n()
const { me, load: loadMe } = useMe()
const { org, can } = useOrg()

const accounts = ref<OrgAccount[]>([])
const name = ref('')
const renaming = ref<OrgAccount | null>(null)
const newName = ref('')
const pendingDelete = ref<OrgAccount | null>(null)
const busy = ref(false)
const error = ref('')

const columns = computed<TableColumn[]>(() => [
  { key: 'name', label: t('members.name') },
  { key: 'actions', label: '' },
])
const mine = (id: string) => !!me.value?.accounts.some((a) => a.id === id)
const message = (e: unknown) => (e instanceof Error ? e.message : String(e))

async function refresh() {
  if (!org.value) return
  const id = org.value.id
  try {
    const res = await api<OrgAccount[]>(`/api/orgs/${id}/accounts`)
    // Org switched while loading.
    if (id === org.value?.id) accounts.value = res
  } catch (e) {
    if (id === org.value?.id) error.value = message(e)
  }
}

async function run(fn: () => Promise<unknown>) {
  busy.value = true
  error.value = ''
  try {
    await fn()
    // The account switcher and route guard read accounts from /api/me.
    await loadMe()
    await refresh()
  } catch (e) {
    error.value = message(e)
  } finally {
    busy.value = false
  }
}

const create = () =>
  run(async () => {
    await api(`/api/orgs/${org.value?.id}/accounts`, { method: 'POST', body: JSON.stringify({ name: name.value }) })
    name.value = ''
  })

function openRename(a: OrgAccount) {
  renaming.value = a
  newName.value = a.name
}

const rename = () =>
  run(async () => {
    await api(`/api/orgs/${org.value?.id}/accounts/${renaming.value?.id}`, { method: 'PATCH', body: JSON.stringify({ name: newName.value }) })
    renaming.value = null
  })

const remove = () =>
  run(async () => {
    await api(`/api/orgs/${org.value?.id}/accounts/${pendingDelete.value?.id}`, { method: 'DELETE' })
    pendingDelete.value = null
  })

watch(
  () => org.value?.id,
  () => {
    error.value = ''
    accounts.value = []
    refresh()
  },
  { immediate: true },
)
</script>

<template>
  <template v-if="org">
    <p v-if="error" role="alert">{{ error }}</p>
    <Section :label="t('nav.accounts')" :description="t('accounts.hint')">
      <Card v-if="can('account:write')">
        <form class="row" @submit.prevent="create">
          <TextInput v-model="name" :placeholder="t('accounts.name')" :aria-label="t('accounts.name')" :invalid="!!name && !NAME.test(name)" />
          <Button type="submit" variant="accent" :disabled="busy || !NAME.test(name)">{{ t('accounts.create') }}</Button>
        </form>
        <small class="muted">{{ t('accounts.nameHint') }}</small>
      </Card>
      <DataTable :columns="columns" :rows="accounts" row-key="id">
        <template #cell-name="{ row }">
          <span class="row">
            <router-link v-if="mine(row.id)" :to="accountPath(row.id, 'settings')" class="mono">{{ row.name }}</router-link>
            <span v-else class="mono">{{ row.name }}</span>
            <Tag v-if="row.name === 'default'">{{ t('accounts.default') }}</Tag>
          </span>
        </template>
        <template #cell-actions="{ row }">
          <span v-if="can('account:write') && row.name !== 'default'" class="row">
            <Button size="sm" :disabled="busy" @click="openRename(row)">{{ t('accounts.rename') }}</Button>
            <Button variant="danger" size="sm" :disabled="busy" @click="pendingDelete = row">{{ t('roles.delete') }}</Button>
          </span>
        </template>
      </DataTable>
    </Section>

    <Dialog :open="!!renaming" :title="t('accounts.rename')" @update:open="(o) => !o && !busy && (renaming = null)">
      <TextInput v-model="newName" :aria-label="t('accounts.name')" :invalid="!NAME.test(newName)" @keydown.enter="NAME.test(newName) && !busy && rename()" />
      <p v-if="error" role="alert">{{ error }}</p>
      <template #actions>
        <Button :disabled="busy" @click="renaming = null">{{ t('profile.cancel') }}</Button>
        <Button variant="accent" :disabled="busy || !NAME.test(newName)" @click="rename">{{ t('org.save') }}</Button>
      </template>
    </Dialog>

    <Dialog
      :open="!!pendingDelete"
      :title="t('accounts.deleteTitle')"
      :description="t('accounts.deleteBody', { name: pendingDelete?.name })"
      @update:open="(o) => !o && !busy && (pendingDelete = null)"
    >
      <p v-if="error" role="alert">{{ error }}</p>
      <template #actions>
        <Button :disabled="busy" @click="pendingDelete = null">{{ t('profile.cancel') }}</Button>
        <Button variant="danger" :disabled="busy" @click="remove">{{ t('roles.delete') }}</Button>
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
</style>
