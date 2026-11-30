<script setup lang="ts">
import { Button, Dialog, SegmentedControl, TextInput } from '@asterism-dev/lumen'
import { ArrowDown, ArrowUp, ChartLine, Pencil, Plus, Trash2 } from '@lucide/vue'
import { computed, onBeforeUnmount, ref, toRaw, watch, watchEffect } from 'vue'
import { useI18n } from 'vue-i18n'
import { useRoute, useRouter } from 'vue-router'

import { api, ApiError } from '@/api'
import DashboardPanel from '@/components/DashboardPanel.vue'
import PanelEditor from '@/components/PanelEditor.vue'
import TagList from '@/components/TagList.vue'
import TagsEditor from '@/components/TagsEditor.vue'
import { copyPanel, exampleQuery, nameValid, newPanel, panelKey, type Dashboard, type Panel } from '@/composables/dashboards'
import { userTags, type Tags } from '@/composables/tags'
import { presets, rangeFor, type Preset } from '@/composables/telemetry'
import { memberNames, useAccount } from '@/composables/useAccount'
import { useCrumbs } from '@/composables/useCrumbs'
import { EmptyState, PageHeader } from '@/ui'

const { t } = useI18n()
const { account, can } = useAccount()
const route = useRoute()
const router = useRouter()
const { setCrumbs } = useCrumbs()

const dash = ref<Dashboard | null>(null)
const names = ref<Record<string, string>>({})
const error = ref('')
const preset = ref<Preset>('6h')
const zoomed = ref<{ from: Date; to: Date } | null>(null)
const range = ref(rangeFor('6h', new Date()))
const editing = ref(false)
const draft = ref<{ name: string; tags: Tags; panels: Panel[] }>({ name: '', tags: {}, panels: [] })
const tagsValid = ref(true)
const editorOpen = ref(false)
const editIndex = ref<number | null>(null)
const editorPanel = ref<Panel | null>(null)
const busy = ref(false)
const saveError = ref('')
const conflict = ref(false)
const deleteOpen = ref(false)

const id = computed(() => String(route.params.dashboardId))
const presetOptions = presets.map((p) => ({ value: p, label: p.replace(/(\d+)/, '$1 ') }))
const panels = computed(() => (editing.value ? draft.value.panels : (dash.value?.panels ?? [])))

function setRange() {
  range.value = zoomed.value ?? rangeFor(preset.value, new Date())
}
watch([preset, zoomed], setRange)

function pick(p: Preset | '') {
  if (p) preset.value = p
  zoomed.value = null
}

async function load() {
  if (!account.value) return false
  const { id: accountId, orgId } = account.value
  const want = id.value
  try {
    const [d, ns] = await Promise.all([api<Dashboard>(`/api/accounts/${accountId}/dashboards/${want}`), memberNames(orgId)])
    if (want !== id.value) return false
    dash.value = d
    names.value = ns
    error.value = ''
    if (route.query.edit && d.canEdit && !editing.value) startEdit()
    return true
  } catch (e) {
    if (want === id.value) error.value = e instanceof Error ? e.message : String(e)
    return false
  }
}

function startEdit() {
  const d = dash.value
  if (!d) return
  draft.value = { name: d.name, tags: userTags(d.tags), panels: d.panels.map((p) => copyPanel(toRaw(p))) }
  saveError.value = ''
  conflict.value = false
  editing.value = true
}

function stopEdit() {
  editing.value = false
  if (route.query.edit) router.replace({ query: {} })
}

function openEditor(i: number | null, p?: Panel) {
  editIndex.value = i
  editorPanel.value = i === null ? (p ?? null) : (draft.value.panels[i] ?? null)
  editorOpen.value = true
}

function applyPanel(p: Panel) {
  if (editIndex.value === null) draft.value.panels.push(p)
  else draft.value.panels[editIndex.value] = p
}

function move(i: number, by: number) {
  const ps = draft.value.panels
  const [p] = ps.splice(i, 1)
  if (p) ps.splice(i + by, 0, p)
}

function addExample() {
  startEdit()
  openEditor(null, { ...newPanel(exampleQuery), title: t('dashboards.exampleTitle') })
}

async function save() {
  const d = dash.value
  if (!d || !account.value) return
  const url = `/api/accounts/${account.value.id}/dashboards/${d.id}`
  busy.value = true
  saveError.value = ''
  try {
    const saved = await api<Dashboard>(url, {
      method: 'PUT',
      body: JSON.stringify({ name: draft.value.name.trim(), panels: draft.value.panels, updatedAt: d.updatedAt }),
    })
    if (can('telemetry:dashboard:tag') && JSON.stringify(draft.value.tags) !== JSON.stringify(userTags(d.tags)))
      saved.tags = (await api<{ tags: Tags }>(`${url}/tags`, { method: 'PUT', body: JSON.stringify({ tags: draft.value.tags }) })).tags
    dash.value = saved
    stopEdit()
  } catch (e) {
    if (e instanceof ApiError && e.status === 409) conflict.value = true
    else saveError.value = e instanceof Error ? e.message : String(e)
  } finally {
    busy.value = false
  }
}

// Edits stay open until the latest version is in, so a failed reload loses nothing.
async function reload() {
  saveError.value = ''
  if (!(await load())) {
    saveError.value = error.value
    return
  }
  conflict.value = false
  stopEdit()
}

// Debounced: synced charts may each report a zoom, and quick re-zooms shouldn't re-query every panel each time.
let zoomTimer = 0
function zoomTo(a: number, b: number) {
  window.clearTimeout(zoomTimer)
  zoomTimer = window.setTimeout(() => (zoomed.value = { from: new Date(a * 1000), to: new Date(b * 1000) }), 300)
}

async function remove() {
  if (!dash.value || !account.value) return
  busy.value = true
  try {
    await api(`/api/accounts/${account.value.id}/dashboards/${dash.value.id}`, { method: 'DELETE' })
    router.push(`/accounts/${account.value.id}/dashboards`)
  } catch (e) {
    saveError.value = e instanceof Error ? e.message : String(e)
  } finally {
    busy.value = false
    deleteOpen.value = false
  }
}

watchEffect(() => {
  if (dash.value) setCrumbs(route.path, [{ label: dash.value.name }])
})

watch(
  () => [account.value?.id, id.value],
  () => {
    dash.value = null
    editing.value = false
    zoomed.value = null
    setRange()
    load()
  },
  { immediate: true },
)

// Moving ranges follow now; a zoomed range and an open editor stay put.
const refresh = () => document.visibilityState === 'visible' && !zoomed.value && !editing.value && setRange()
const timer = window.setInterval(refresh, 30000)
document.addEventListener('visibilitychange', refresh)
onBeforeUnmount(() => {
  window.clearInterval(timer)
  window.clearTimeout(zoomTimer)
  document.removeEventListener('visibilitychange', refresh)
})
</script>

<template>
  <template v-if="account">
    <p v-if="error && !dash" role="alert" class="load-error">{{ error }}</p>
    <template v-if="dash">
      <PageHeader :icon="ChartLine" :title="dash.name" :subtitle="t('resource.createdBy', { name: names[dash.createdBy] ?? dash.createdBy.slice(0, 8) })">
        <template #tags>
          <TagList :tags="dash.tags" />
        </template>
        <Button v-if="dash.canEdit && !editing" :icon="Pencil" @click="startEdit">{{ t('dashboards.edit') }}</Button>
      </PageHeader>
      <div class="page-body">
        <div v-if="editing" class="editbar">
          <label>
            {{ t('dashboards.name') }}
            <TextInput v-model="draft.name" :aria-label="t('dashboards.name')" :invalid="!nameValid(draft.name)" />
          </label>
          <div class="editbar__tags">
            {{ t('tags.title') }}
            <TagsEditor v-model="draft.tags" v-model:valid="tagsValid" :disabled="!can('telemetry:dashboard:tag')" />
          </div>
          <div class="actions">
            <Button :icon="Plus" :disabled="draft.panels.length >= 20" @click="openEditor(null)">{{ t('dashboards.addPanel') }}</Button>
            <Button v-if="dash.canDelete" variant="danger" :icon="Trash2" :disabled="busy" @click="deleteOpen = true">{{ t('dashboards.delete') }}</Button>
            <Button :disabled="busy" @click="stopEdit">{{ t('profile.cancel') }}</Button>
            <Button variant="accent" :disabled="busy || !nameValid(draft.name) || !tagsValid" @click="save">{{ t('dashboards.save') }}</Button>
          </div>
        </div>
        <div v-if="conflict" role="alert" class="conflict">
          <span>{{ t('dashboards.conflict') }}</span>
          <Button size="sm" @click="reload">{{ t('dashboards.reload') }}</Button>
        </div>
        <p v-if="saveError" role="alert">{{ saveError }}</p>
        <div class="toolbar">
          <span class="muted small">{{ t('telemetry.zoomHint') }}</span>
          <SegmentedControl :model-value="zoomed ? '' : preset" :options="presetOptions" size="sm" @update:model-value="pick" />
        </div>
        <EmptyState v-if="!panels.length" :title="t('dashboards.noPanels')" :text="t('dashboards.noPanelsText')">
          <div class="example">
            <code class="mono">{{ exampleQuery }}</code>
            <div v-if="dash.canEdit">
              <Button variant="accent" :icon="Plus" @click="addExample">{{ t('dashboards.addExample') }}</Button>
            </div>
          </div>
        </EmptyState>
        <div class="grid">
          <div v-for="(p, i) in panels" :key="panelKey(toRaw(p))" :class="['cell', p.width]">
            <div v-if="editing" class="cell-tools">
              <Button size="sm" variant="ghost" :icon="ArrowUp" :disabled="i === 0" :aria-label="t('dashboards.moveUp')" :title="t('dashboards.moveUp')" @click="move(i, -1)" />
              <Button
                size="sm"
                variant="ghost"
                :icon="ArrowDown"
                :disabled="i === panels.length - 1"
                :aria-label="t('dashboards.moveDown')"
                :title="t('dashboards.moveDown')"
                @click="move(i, 1)"
              />
              <Button size="sm" variant="ghost" :icon="Pencil" :aria-label="t('dashboards.editPanel')" :title="t('dashboards.editPanel')" @click="openEditor(i)" />
              <Button size="sm" variant="ghost" :icon="Trash2" :aria-label="t('dashboards.removePanel')" :title="t('dashboards.removePanel')" @click="draft.panels.splice(i, 1)" />
            </div>
            <DashboardPanel
              :account-id="account.id"
              :panel="p"
              :from="range.from"
              :to="range.to"
              :sync-key="`dashboard:${dash.id}`"
              @zoom="zoomTo"
              @reset="zoomed = null"
            />
          </div>
        </div>
      </div>
      <PanelEditor v-model:open="editorOpen" :account-id="account.id" :panel="editorPanel" :adding="editIndex === null" :from="range.from" :to="range.to" @save="applyPanel" />
      <Dialog :open="deleteOpen" :title="t('dashboards.deleteTitle')" @update:open="(o) => !busy && (deleteOpen = o)">
        <p>{{ t('dashboards.deleteText', { name: dash.name }) }}</p>
        <template #actions>
          <Button :disabled="busy" @click="deleteOpen = false">{{ t('profile.cancel') }}</Button>
          <Button variant="danger" :disabled="busy" @click="remove">{{ t('dashboards.delete') }}</Button>
        </template>
      </Dialog>
    </template>
  </template>
</template>

<style scoped>
.editbar {
  display: grid;
  grid-template-columns: repeat(auto-fit, minmax(min(220px, 100%), 1fr));
  align-items: end;
  gap: 8px;
}
.editbar label,
.editbar__tags {
  display: grid;
  gap: 4px;
  min-width: 0;
}
.actions {
  display: flex;
  flex-wrap: wrap;
  gap: 8px;
  grid-column: 1 / -1;
}
.conflict {
  display: flex;
  flex-wrap: wrap;
  align-items: center;
  gap: 8px;
  color: var(--warning);
}
.toolbar {
  display: flex;
  flex-wrap: wrap;
  align-items: center;
  justify-content: space-between;
  gap: 8px;
}
.small {
  font-size: 0.75rem;
}
.example {
  display: grid;
  gap: 8px;
  min-width: 0;
}
.example code {
  font-size: 0.75rem;
  overflow-wrap: anywhere;
}
.grid {
  display: grid;
  grid-template-columns: repeat(2, minmax(0, 1fr));
  gap: 12px;
}
.cell {
  display: grid;
  gap: 4px;
  min-width: 0;
  align-content: start;
}
.cell.full {
  grid-column: 1 / -1;
}
.cell-tools {
  display: flex;
  justify-content: flex-end;
  gap: 2px;
}
@media (max-width: 760px) {
  .grid {
    grid-template-columns: minmax(0, 1fr);
  }
}
p {
  margin: 0;
}
</style>
