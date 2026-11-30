<script setup lang="ts">
import { Button, Dialog } from '@asterism-dev/lumen'
import { Network as NetworkIcon, Plus } from '@lucide/vue'
import { ref, watch } from 'vue'
import { useI18n } from 'vue-i18n'

import { api } from '@/api'
import CreateNetworkDialog from '@/components/CreateNetworkDialog.vue'
import TagList from '@/components/TagList.vue'
import TagsDialog from '@/components/TagsDialog.vue'
import { useAccount } from '@/composables/useAccount'
import { EmptyState, Page, ResourceList, ResourceRow, Tag } from '@/ui'

interface Network {
  id: string
  name: string
  subnet: string
  tags: Record<string, string>
  vmCount: number
  canDelete: boolean
}

const { t } = useI18n()
const { account, can } = useAccount()

const networks = ref<Network[]>([])
const error = ref('')
const addOpen = ref(false)
const pendingDelete = ref<Network | null>(null)
const tagging = ref<Network | null>(null)
const taggingTags = ref<Record<string, string> | null>(null)
const busy = ref(false)
const loaded = ref(false)

function editTags(n: Network) {
  tagging.value = n
  taggingTags.value = n.tags
}

const message = (e: unknown) => (e instanceof Error ? e.message : String(e))

async function refresh() {
  if (!account.value) return
  const id = account.value.id
  try {
    const res = await api<Network[]>(`/api/accounts/${id}/networks`)
    if (id !== account.value?.id) return
    networks.value = res
    loaded.value = true
  } catch (e) {
    if (id === account.value?.id) error.value = message(e)
  }
}

async function remove(n: Network) {
  busy.value = true
  error.value = ''
  try {
    await api(`/api/accounts/${account.value?.id}/networks/${n.id}`, { method: 'DELETE' })
    await refresh()
  } catch (e) {
    error.value = message(e)
  } finally {
    pendingDelete.value = null
    busy.value = false
  }
}

watch(
  () => account.value?.id,
  () => {
    error.value = ''
    networks.value = []
    loaded.value = false
    refresh()
  },
  { immediate: true },
)
</script>

<template>
  <Page v-if="account" :icon="NetworkIcon" :title="t('nav.networks')" :subtitle="t('networks.subtitle')">
    <template #actions>
      <Button v-if="can('compute:network:create')" variant="accent" :icon="Plus" @click="addOpen = true">{{ t('networks.create') }}</Button>
    </template>
    <p v-if="error" role="alert">{{ error }}</p>
    <EmptyState v-if="loaded && !networks.length" :label="t('nav.networks')" :title="t('networks.empty')" :text="t('networks.emptyText')" command="observatory network create backend">
      <Button v-if="can('compute:network:create')" variant="accent" :icon="Plus" @click="addOpen = true">{{ t('networks.create') }}</Button>
    </EmptyState>
    <ResourceList v-else :count="networks.length" :empty="t('networks.empty')">
      <ResourceRow v-for="n in networks" :key="n.id" :title="n.name" :meta="n.subnet">
        <template #tags>
          <Tag>{{ n.vmCount }} {{ t('networks.vmCount') }}</Tag>
          <TagList :tags="n.tags" />
        </template>
        <small v-if="n.canDelete && n.vmCount > 0">{{ t('networks.deleteBlocked') }}</small>
        <template #actions>
          <Button size="sm" variant="ghost" @click="editTags(n)">{{ t('tags.title') }}</Button>
          <Button
            v-if="n.canDelete"
            size="sm"
            variant="ghost"
            :disabled="busy || n.vmCount > 0"
            :title="n.vmCount > 0 ? t('networks.deleteBlocked') : undefined"
            @click="pendingDelete = n"
          >{{ t('networks.delete') }}</Button>
        </template>
      </ResourceRow>
    </ResourceList>
    <CreateNetworkDialog v-model:open="addOpen" :account-id="account.id" @created="refresh" />
    <TagsDialog
      v-model="taggingTags"
      :name="tagging?.name ?? ''"
      :url="`/api/accounts/${account.id}/networks/${tagging?.id}/tags`"
      :disabled="!can('compute:network:tag')"
      @saved="refresh"
    />
    <Dialog
      :open="!!pendingDelete"
      :title="t('networks.deleteTitle')"
      :description="t('networks.deleteBody', { name: pendingDelete?.name })"
      @update:open="(o) => !o && !busy && (pendingDelete = null)"
    >
      <template #actions>
        <Button :disabled="busy" @click="pendingDelete = null">{{ t('profile.cancel') }}</Button>
        <Button variant="danger" :disabled="busy" @click="pendingDelete && remove(pendingDelete)">{{ t('networks.delete') }}</Button>
      </template>
    </Dialog>
  </Page>
</template>

