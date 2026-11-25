<script setup lang="ts">
import { Button, Dialog, TextInput } from '@asterism-dev/lumen'
import { KeyRound, Plus } from '@lucide/vue'
import { computed, ref, watch } from 'vue'
import { useI18n } from 'vue-i18n'

import { api } from '@/api'
import EnvVarDialog from '@/components/EnvVarDialog.vue'
import TagList from '@/components/TagList.vue'
import type { EnvVar } from '@/composables/env'
import { useAccount } from '@/composables/useAccount'
import { CopyButton, EmptyState, FilterBar, Page, ResourceList, ResourceRow, Tag } from '@/ui'

const { t } = useI18n()
const { account, can } = useAccount()

const vars = ref<EnvVar[]>([])
const error = ref('')
const busy = ref(false)
const formOpen = ref(false)
const editing = ref<EnvVar | null>(null)
const pendingDelete = ref<EnvVar | null>(null)
const loaded = ref(false)
const search = ref('')

const rows = computed(() => {
  const q = search.value.trim().toLowerCase()
  return vars.value.filter((v) => !q || v.name.toLowerCase().includes(q))
})

async function refresh() {
  if (!account.value) return
  const id = account.value.id
  try {
    const res = await api<{ vars: EnvVar[] }>(`/api/accounts/${id}/env`)
    // Account switched while loading.
    if (id !== account.value?.id) return
    vars.value = res.vars
    loaded.value = true
  } catch (e) {
    if (id === account.value?.id) error.value = e instanceof Error ? e.message : String(e)
  }
}

function openAdd() {
  editing.value = null
  formOpen.value = true
}

function openEdit(v: EnvVar) {
  editing.value = v
  formOpen.value = true
}

async function remove() {
  if (!pendingDelete.value) return
  busy.value = true
  error.value = ''
  try {
    await api(`/api/accounts/${account.value?.id}/env/${pendingDelete.value.id}`, { method: 'DELETE' })
    pendingDelete.value = null
  } catch (e) {
    error.value = e instanceof Error ? e.message : String(e)
    pendingDelete.value = null
  } finally {
    busy.value = false
  }
  await refresh()
}

watch(
  () => account.value?.id,
  () => {
    error.value = ''
    vars.value = []
    loaded.value = false
    refresh()
  },
  { immediate: true },
)
</script>

<template>
  <Page v-if="account" :icon="KeyRound" :title="t('nav.env')" :subtitle="t('env.subtitle')">
    <template #actions>
      <Button v-if="can('secrets:env:set')" variant="accent" :icon="Plus" @click="openAdd">{{ t('env.add') }}</Button>
    </template>
    <p v-if="error" role="alert">{{ error }}</p>
    <EnvVarDialog v-model:open="formOpen" :account-id="account.id" :editing="editing" @saved="refresh" @conflict="refresh" />
    <EmptyState v-if="loaded && !vars.length" :label="t('nav.env')" :title="t('env.empty')" :text="t('env.emptyText')" command="observatory var set API_URL --value https://api.example.com">
      <Button v-if="can('secrets:env:set')" variant="accent" :icon="Plus" @click="openAdd">{{ t('env.add') }}</Button>
    </EmptyState>
    <template v-else>
      <FilterBar>
        <template #end>
          <TextInput v-model="search" type="search" :placeholder="t('env.search')" :aria-label="t('env.search')" />
        </template>
      </FilterBar>
      <ResourceList :count="rows.length" :empty="vars.length ? t('env.noMatch') : t('env.empty')">
        <ResourceRow v-for="v in rows" :key="v.id" :title="v.name" :meta="v.hosts.length ? v.hosts.join(' · ') : undefined">
          <template #tags>
            <Tag :tone="v.kind === 'secret' ? 'warning' : 'default'">{{ v.kind }}</Tag>
            <TagList :tags="v.tags" />
          </template>
          <span v-if="v.kind === 'secret'" class="mono">••••••</span>
          <span v-else class="mono value">{{ v.value }}<CopyButton :text="v.value ?? ''" /></span>
          <template #actions>
            <Button v-if="v.canEdit" size="sm" variant="ghost" @click="openEdit(v)">{{ t('env.edit') }}</Button>
            <Button v-if="v.canDelete" size="sm" variant="ghost" @click="pendingDelete = v">{{ t('env.delete') }}</Button>
          </template>
        </ResourceRow>
      </ResourceList>
    </template>
    <Dialog
      :open="!!pendingDelete"
      :title="t('env.deleteTitle')"
      :description="t('env.deleteBody', { name: pendingDelete?.name })"
      @update:open="(o) => !o && !busy && (pendingDelete = null)"
    >
      <template #actions>
        <Button :disabled="busy" @click="pendingDelete = null">{{ t('profile.cancel') }}</Button>
        <Button variant="danger" :disabled="busy" @click="remove">{{ t('env.delete') }}</Button>
      </template>
    </Dialog>
  </Page>
</template>

<style scoped>
.value {
  display: inline-flex;
  align-items: center;
  gap: 4px;
  min-width: 0;
  overflow-wrap: anywhere;
}
</style>
