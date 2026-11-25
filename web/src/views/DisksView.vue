<script setup lang="ts">
import { Button, Dialog, TextInput } from '@asterism-dev/lumen'
import { HardDrive, Plus } from '@lucide/vue'
import { computed, onBeforeUnmount, ref, watch } from 'vue'
import { useI18n } from 'vue-i18n'

import { api } from '@/api'
import CopyDiskDialog from '@/components/CopyDiskDialog.vue'
import CreateDiskDialog from '@/components/CreateDiskDialog.vue'
import GrowDiskDialog from '@/components/GrowDiskDialog.vue'
import TagList from '@/components/TagList.vue'
import TagsDialog from '@/components/TagsDialog.vue'
import { memberNames, useAccount } from '@/composables/useAccount'
import { EmptyState, FilterBar, Meter, Page, ResourceList, ResourceRow, Tag } from '@/ui'

interface Disk {
  id: string
  name: string
  tags: Record<string, string>
  sizeGB: number
  allocatedBytes: number
  state: 'creating' | 'ready' | 'growing' | 'releasing' | 'missing'
  exportError?: string
  attachment?: { vm: { id: string; name: string }; mountPath: string }
  createdBy: string
  canUpdate: boolean
  canDelete: boolean
  canUse: boolean
}

const tones = { ready: 'success', creating: 'warning', growing: 'warning', releasing: 'warning', missing: 'danger' } as const

const { t } = useI18n()
const { account, can } = useAccount()

const disks = ref<Disk[]>([])
const names = ref<Record<string, string>>({})
const storageOnline = ref(true)
const error = ref('')
const createOpen = ref(false)
const copying = ref<Disk | null>(null)
const growing = ref<Disk | null>(null)
const pendingRelease = ref<Disk | null>(null)
const pendingDelete = ref<Disk | null>(null)
const tagging = ref<Disk | null>(null)
const taggingTags = ref<Record<string, string> | null>(null)
const busy = ref(false)
const loaded = ref(false)
const search = ref('')

const rows = computed(() => {
  const q = search.value.trim().toLowerCase()
  return disks.value.filter((d) => !q || d.name.includes(q))
})
function editTags(d: Disk) {
  tagging.value = d
  taggingTags.value = d.tags
}
const message = (e: unknown) => (e instanceof Error ? e.message : String(e))
const usedGB = (d: Disk) => d.allocatedBytes / 1024 ** 3

async function refresh() {
  if (!account.value) return
  const id = account.value.id
  try {
    const res = await api<{ disks: Disk[]; storageOnline: boolean }>(`/api/accounts/${id}/disks`)
    if (id === account.value?.id) {
      disks.value = res.disks
      storageOnline.value = res.storageOnline
      loaded.value = true
    }
  } catch (e) {
    if (id === account.value?.id) error.value = message(e)
  }
}

async function act(fn: () => Promise<unknown>) {
  busy.value = true
  error.value = ''
  try {
    await fn()
    await refresh()
  } catch (e) {
    error.value = message(e)
  } finally {
    pendingRelease.value = null
    pendingDelete.value = null
    busy.value = false
  }
}

const release = (d: Disk) => act(() => api(`/api/accounts/${account.value?.id}/disks/${d.id}/release`, { method: 'POST' }))
const remove = (d: Disk) => act(() => api(`/api/accounts/${account.value?.id}/disks/${d.id}`, { method: 'DELETE' }))

const timer = window.setInterval(() => document.visibilityState === 'visible' && refresh(), 5000)
onBeforeUnmount(() => window.clearInterval(timer))

watch(
  () => account.value?.id,
  () => {
    error.value = ''
    disks.value = []
    names.value = {}
    loaded.value = false
    refresh()
    const id = account.value?.id
    if (account.value) memberNames(account.value.orgId).then((ns) => id === account.value?.id && (names.value = ns))
  },
  { immediate: true },
)
</script>

<template>
  <Page v-if="account" :icon="HardDrive" :title="t('nav.disks')" :subtitle="t('disks.subtitle')">
    <template #actions>
      <Button v-if="can('compute:disk:create')" variant="accent" :icon="Plus" @click="createOpen = true">{{ t('disks.create') }}</Button>
    </template>
    <p v-if="!storageOnline" role="alert">{{ t('disks.storageOffline') }}</p>
    <p v-if="error" role="alert">{{ error }}</p>
    <EmptyState v-if="loaded && !disks.length" :label="t('nav.disks')" :title="t('disks.empty')" :text="t('disks.emptyText')" command="observatory disk create data --size 20">
      <Button v-if="can('compute:disk:create')" variant="accent" :icon="Plus" @click="createOpen = true">{{ t('disks.create') }}</Button>
    </EmptyState>
    <template v-else>
      <FilterBar>
        <template #end>
          <TextInput v-model="search" type="search" :placeholder="t('disks.search')" :aria-label="t('disks.search')" />
        </template>
      </FilterBar>
      <ResourceList :count="rows.length" :empty="disks.length ? t('disks.noMatch') : t('disks.empty')">
        <ResourceRow v-for="d in rows" :key="d.id" :title="d.name" :meta="`${usedGB(d).toFixed(1)} / ${d.sizeGB} GB`" :tone="tones[d.state]">
          <template #tags>
            <Tag :tone="tones[d.state]">{{ t(`disks.states.${d.state}`) }}</Tag>
            <TagList :tags="d.tags" />
          </template>
          <Meter :label="t('usage.dsk')" :percent="d.sizeGB ? (usedGB(d) / d.sizeGB) * 100 : null" />
          <span v-if="d.attachment">{{ t('disks.attachedTo') }} <router-link :to="`/accounts/${account.id}/vms/${d.attachment.vm.id}`" class="mono">{{ d.attachment.vm.name }}</router-link></span>
          <span class="muted">{{ t('resource.createdBy', { name: names[d.createdBy] ?? d.createdBy.slice(0, 8) }) }}</span>
          <small v-if="d.exportError" role="alert">{{ d.exportError }}</small>
          <template #actions>
            <Button v-if="d.canUse" size="sm" variant="ghost" :disabled="busy" @click="copying = d">{{ t('disks.copy') }}</Button>
            <Button v-if="d.canUpdate" size="sm" variant="ghost" :disabled="busy" @click="growing = d">{{ t('disks.grow') }}</Button>
            <Button v-if="d.canUpdate && d.state === 'releasing'" size="sm" variant="ghost" :disabled="busy" @click="pendingRelease = d">{{ t('disks.release') }}</Button>
            <Button size="sm" variant="ghost" :disabled="busy" @click="editTags(d)">{{ t('tags.title') }}</Button>
            <Button v-if="d.canDelete" size="sm" variant="ghost" :disabled="busy" @click="pendingDelete = d">{{ t('disks.delete') }}</Button>
          </template>
        </ResourceRow>
      </ResourceList>
    </template>
    <CreateDiskDialog v-model:open="createOpen" :account-id="account.id" @created="refresh" />
    <TagsDialog
      v-model="taggingTags"
      :name="tagging?.name ?? ''"
      :url="`/api/accounts/${account.id}/disks/${tagging?.id}/tags`"
      :disabled="!can('compute:disk:tag')"
      @saved="refresh"
    />
    <CopyDiskDialog
      :open="!!copying"
      :account-id="account.id"
      :disk-id="copying?.id ?? ''"
      :disk-name="copying?.name ?? ''"
      :unsettled="!!copying && (!!copying.attachment || ['releasing', 'creating', 'growing'].includes(copying.state))"
      @update:open="(o) => !o && (copying = null)"
      @copied="refresh"
    />
    <GrowDiskDialog
      :open="!!growing"
      :account-id="account.id"
      :disk-id="growing?.id ?? ''"
      :disk-name="growing?.name ?? ''"
      :current-g-b="growing?.sizeGB ?? 0"
      :attached="!!growing?.attachment"
      @update:open="(o) => !o && (growing = null)"
      @grown="refresh"
    />
    <Dialog
      :open="!!pendingRelease"
      :title="t('disks.releaseTitle')"
      :description="t('disks.releaseBody', { name: pendingRelease?.name })"
      @update:open="(o) => !o && !busy && (pendingRelease = null)"
    >
      <template #actions>
        <Button :disabled="busy" @click="pendingRelease = null">{{ t('profile.cancel') }}</Button>
        <Button variant="danger" :disabled="busy" @click="pendingRelease && release(pendingRelease)">{{ t('disks.release') }}</Button>
      </template>
    </Dialog>
    <Dialog
      :open="!!pendingDelete"
      :title="t('disks.deleteTitle')"
      :description="t('disks.deleteBody', { name: pendingDelete?.name })"
      @update:open="(o) => !o && !busy && (pendingDelete = null)"
    >
      <template #actions>
        <Button :disabled="busy" @click="pendingDelete = null">{{ t('profile.cancel') }}</Button>
        <Button variant="danger" :disabled="busy" @click="pendingDelete && remove(pendingDelete)">{{ t('disks.delete') }}</Button>
      </template>
    </Dialog>
  </Page>
</template>

