<script setup lang="ts">
import { Button, TextInput } from '@asterism-dev/lumen'
import { Layers, Plus } from '@lucide/vue'
import { computed, ref, watch } from 'vue'
import { useI18n } from 'vue-i18n'
import { useRouter } from 'vue-router'

import { api } from '@/api'
import CreateImageDialog from '@/components/CreateImageDialog.vue'
import DefaultImageSection from '@/components/DefaultImageSection.vue'
import TagList from '@/components/TagList.vue'
import { buildTones, formatBytes, shortDigest, type Image } from '@/composables/images'
import { useAccount } from '@/composables/useAccount'
import { EmptyState, FilterBar, Page, ResourceList, ResourceRow, Tag } from '@/ui'

const { t } = useI18n()
const { account, can } = useAccount()
const router = useRouter()

const items = ref<Image[]>([])
const search = ref('')
const error = ref('')
const loaded = ref(false)
const createOpen = ref(false)

const rows = computed(() => {
  const q = search.value.trim().toLowerCase()
  return items.value.filter((v) => !q || v.ref.toLowerCase().includes(q))
})
// The list adds the platform's images, which open only in the platform account.
const own = (v: Image) => !v.platform && v.accountId === account.value?.id

async function refresh() {
  if (!account.value) return
  const id = account.value.id
  try {
    const list = await api<Image[]>(`/api/accounts/${id}/images`)
    if (id !== account.value?.id) return
    items.value = list
    loaded.value = true
  } catch (e) {
    if (id === account.value?.id) error.value = e instanceof Error ? e.message : String(e)
  }
}

const created = (id: string) => router.push(`/accounts/${account.value?.id}/images/${id}`)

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
  <Page v-if="account" :icon="Layers" :title="t('nav.images')" :subtitle="t('images.subtitle')">
    <template #actions>
      <Button v-if="can('images:image:create')" variant="accent" :icon="Plus" @click="createOpen = true">{{ t('images.create') }}</Button>
    </template>
    <p v-if="error" role="alert">{{ error }}</p>
    <EmptyState v-if="loaded && !items.some(own)" :label="t('nav.images')" :title="t('images.empty')" :text="t('images.emptyText')" command="observatory image create my-tools">
      <Button variant="accent" :icon="Plus" @click="createOpen = true">{{ t('images.create') }}</Button>
    </EmptyState>
    <template v-else>
      <FilterBar>
        <template #end>
          <TextInput v-model="search" type="search" :placeholder="t('images.search')" :aria-label="t('images.search')" />
        </template>
      </FilterBar>
      <ResourceList :count="rows.length" :empty="t('images.noMatch')">
        <ResourceRow
          v-for="v in rows"
          :key="v.id"
          :title="v.ref"
          :meta="v.description || undefined"
          :to="own(v) ? `/accounts/${account.id}/images/${v.id}` : undefined"
          :tone="v.pushError ? 'danger' : v.lastBuildState ? buildTones[v.lastBuildState as keyof typeof buildTones] : 'muted'"
        >
          <template #tags>
            <Tag v-if="!own(v)" strong>{{ t('images.platform') }}</Tag>
            <Tag v-for="tag in Object.keys(v.versionTags).sort()" :key="tag">{{ tag }}</Tag>
            <TagList :tags="v.tags" />
            <Tag v-if="v.pushError" tone="danger" :title="v.pushError">{{ t('images.pushError') }}</Tag>
          </template>
          <span v-if="v.latestDigest" class="mono">{{ shortDigest(v.latestDigest) }}</span>
          <span v-if="v.sizeBytes">{{ formatBytes(v.sizeBytes) }}</span>
          <span v-if="v.lastBuildState">{{ t('images.lastBuild') }}: {{ t(`images.states.${v.lastBuildState}`) }}</span>
        </ResourceRow>
      </ResourceList>
    </template>
    <DefaultImageSection :account-id="account.id" :editable="can('images:image:default')" />
    <CreateImageDialog v-model:open="createOpen" :account-id="account.id" @created="created" />
  </Page>
</template>
