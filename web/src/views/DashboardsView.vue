<script setup lang="ts">
import { Button, Dialog, TextInput } from '@asterism-dev/lumen'
import { ChartLine, Plus } from '@lucide/vue'
import { computed, ref, watch } from 'vue'
import { useI18n } from 'vue-i18n'
import { useRouter } from 'vue-router'

import { api } from '@/api'
import TagList from '@/components/TagList.vue'
import TagsEditor from '@/components/TagsEditor.vue'
import { nameValid, type Dashboard } from '@/composables/dashboards'
import { type Tags } from '@/composables/tags'
import { useAccount } from '@/composables/useAccount'
import { EmptyState, FilterBar, Page, ResourceList, ResourceRow } from '@/ui'

const { t } = useI18n()
const { account, can } = useAccount()
const router = useRouter()

const items = ref<Dashboard[]>([])
const search = ref('')
const error = ref('')
const loaded = ref(false)
const createOpen = ref(false)
const name = ref('')
const tags = ref<Tags>({})
const tagsValid = ref(true)
const busy = ref(false)
const createError = ref('')

const rows = computed(() => {
  const q = search.value.trim().toLowerCase()
  return items.value.filter((d) => !q || d.name.toLowerCase().includes(q))
})

async function refresh() {
  if (!account.value) return
  const id = account.value.id
  try {
    const list = await api<Dashboard[]>(`/api/accounts/${id}/dashboards`)
    if (id !== account.value?.id) return
    items.value = list
    loaded.value = true
  } catch (e) {
    if (id === account.value?.id) error.value = e instanceof Error ? e.message : String(e)
  }
}

function openCreate() {
  name.value = ''
  tags.value = {}
  createError.value = ''
  createOpen.value = true
}

async function create() {
  if (!account.value) return
  busy.value = true
  createError.value = ''
  try {
    const d = await api<Dashboard>(`/api/accounts/${account.value.id}/dashboards`, {
      method: 'POST',
      body: JSON.stringify({ name: name.value.trim(), panels: [], tags: tags.value }),
    })
    createOpen.value = false
    router.push({ path: `/accounts/${account.value.id}/dashboards/${d.id}`, query: { edit: '1' } })
  } catch (e) {
    createError.value = e instanceof Error ? e.message : String(e)
  } finally {
    busy.value = false
  }
}

watch(
  () => account.value?.id,
  () => {
    error.value = ''
    items.value = []
    loaded.value = false
    refresh()
  },
  { immediate: true },
)
</script>

<template>
  <Page v-if="account" :icon="ChartLine" :title="t('nav.dashboards')" :subtitle="t('dashboards.subtitle')">
    <template #actions>
      <Button v-if="can('telemetry:dashboard:create')" variant="accent" :icon="Plus" @click="openCreate">{{ t('dashboards.create') }}</Button>
    </template>
    <p v-if="error" role="alert">{{ error }}</p>
    <EmptyState v-if="loaded && !items.length" :label="t('nav.dashboards')" :title="t('dashboards.empty')" :text="t('dashboards.emptyText')">
      <Button v-if="can('telemetry:dashboard:create')" variant="accent" :icon="Plus" @click="openCreate">{{ t('dashboards.create') }}</Button>
    </EmptyState>
    <template v-else>
      <FilterBar>
        <template #end>
          <TextInput v-model="search" type="search" :placeholder="t('dashboards.search')" :aria-label="t('dashboards.search')" />
        </template>
      </FilterBar>
      <ResourceList :count="rows.length" :empty="t('dashboards.noMatch')">
        <ResourceRow v-for="d in rows" :key="d.id" :title="d.name" :to="`/accounts/${account.id}/dashboards/${d.id}`">
          <template #tags>
            <TagList :tags="d.tags" />
          </template>
          <span>{{ t('dashboards.panelCount', { n: d.panels.length }, d.panels.length) }}</span>
        </ResourceRow>
      </ResourceList>
    </template>
    <Dialog :open="createOpen" :title="t('dashboards.createTitle')" @update:open="(o) => !busy && (createOpen = o)">
      <div class="form">
        <label>
          {{ t('dashboards.name') }}
          <TextInput v-model="name" :aria-label="t('dashboards.name')" :invalid="!!name && !nameValid(name)" />
        </label>
        <span>{{ t('tags.title') }}</span>
        <TagsEditor v-model="tags" v-model:valid="tagsValid" />
      </div>
      <p v-if="createError" role="alert">{{ createError }}</p>
      <template #actions>
        <Button :disabled="busy" @click="createOpen = false">{{ t('profile.cancel') }}</Button>
        <Button variant="accent" :disabled="busy || !nameValid(name) || !tagsValid" @click="create">{{ t('dashboards.create') }}</Button>
      </template>
    </Dialog>
  </Page>
</template>

<style scoped>
.form {
  display: grid;
  gap: 8px;
}
label {
  display: grid;
  gap: 4px;
}
</style>
