<script setup lang="ts">
import { Button, TextInput } from '@asterism-dev/lumen'
import { Plus, X } from '@lucide/vue'
import { computed, ref, watch } from 'vue'
import { useI18n } from 'vue-i18n'

import { api } from '@/api'
import { MAX_TAGS, rowsToTags, tagRowsError, userTags, validTagKey, validTagValue, type TagRow, type Tags } from '@/composables/tags'

// Without url the editor is a form field (v-model follows every edit); with url it saves to that tags endpoint.
const props = defineProps<{ url?: string; disabled?: boolean }>()
const tags = defineModel<Tags>({ default: () => ({}) })
const valid = defineModel<boolean>('valid', { default: true })

const { t } = useI18n()
const rows = ref<TagRow[]>([])
const busy = ref(false)
const saveError = ref('')

const toRows = (x: Tags): TagRow[] => Object.entries(userTags(x)).map(([key, value]) => ({ key, value }))
const canon = (x: Tags) => JSON.stringify(Object.entries(userTags(x)).sort(([a], [b]) => a.localeCompare(b)))
const error = computed(() => tagRowsError(rows.value))
const dirty = computed(() => canon(rowsToTags(rows.value)) !== canon(tags.value))

watch(
  tags,
  (v, old) => {
    if (canon(rowsToTags(rows.value)) === canon(v)) return
    // A polling parent replaces the tags every few seconds; that must not throw away unsaved edits.
    if (props.url && old !== undefined && JSON.stringify(rows.value) !== JSON.stringify(toRows(old))) return
    rows.value = toRows(v)
  },
  { immediate: true },
)
watch(
  rows,
  () => {
    valid.value = !error.value
    if (!props.url && !error.value) tags.value = rowsToTags(rows.value)
  },
  { deep: true },
)

const keyInvalid = (r: TagRow) => (!!r.key || !!r.value) && !validTagKey(r.key)

async function save() {
  if (!props.url) return
  busy.value = true
  saveError.value = ''
  try {
    const res = await api<{ tags: Tags }>(props.url, { method: 'PUT', body: JSON.stringify({ tags: rowsToTags(rows.value) }) })
    tags.value = res.tags ?? {}
  } catch (e) {
    saveError.value = e instanceof Error ? e.message : String(e)
  } finally {
    busy.value = false
  }
}
</script>

<template>
  <div class="tags">
    <div v-for="(r, i) in rows" :key="i" class="tags__row">
      <TextInput v-model="r.key" :placeholder="t('tags.key')" :aria-label="t('tags.key')" :invalid="keyInvalid(r)" :disabled="disabled || busy" />
      <TextInput v-model="r.value" :placeholder="t('tags.value')" :aria-label="t('tags.value')" :invalid="!validTagValue(r.value)" :disabled="disabled || busy" />
      <button v-if="!disabled" type="button" class="tags__remove" :aria-label="t('tags.remove')" :disabled="busy" @click="rows.splice(i, 1)"><X :size="14" /></button>
    </div>
    <span v-if="!rows.length" class="muted">{{ t('tags.none') }}</span>
    <small v-if="error" role="alert">{{ t(`tags.errors.${error}`, { max: MAX_TAGS }) }}</small>
    <div v-if="!disabled" class="tags__actions">
      <Button size="sm" :icon="Plus" :disabled="busy || rows.length >= MAX_TAGS" @click="rows.push({ key: '', value: '' })">{{ t('tags.add') }}</Button>
      <Button v-if="url" size="sm" variant="accent" :disabled="busy || !dirty || !!error" @click="save">{{ t('tags.save') }}</Button>
    </div>
    <p v-if="saveError" role="alert">{{ saveError }}</p>
  </div>
</template>

<style scoped>
.tags {
  display: grid;
  gap: 6px;
}
.tags__row {
  display: grid;
  grid-template-columns: 1fr 1fr auto;
  gap: 6px;
  align-items: center;
}
.tags__remove {
  display: inline-flex;
  padding: 0;
  border: 0;
  background: none;
  color: var(--muted);
  cursor: pointer;
}
.tags__remove:hover {
  color: var(--text);
}
.tags__actions {
  display: flex;
  gap: 6px;
}
</style>
