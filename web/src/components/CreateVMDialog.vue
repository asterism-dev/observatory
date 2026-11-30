<script setup lang="ts">
import { Button, Dialog, NumberInput, Select, TextInput } from '@asterism-dev/lumen'
import { computed, ref, watch } from 'vue'
import { useI18n } from 'vue-i18n'

import { api } from '@/api'
import ImagePicker from '@/components/ImagePicker.vue'
import TagsEditor from '@/components/TagsEditor.vue'
import { defaultSourceLabel, type ImageDefault } from '@/composables/images'
import type { Tags } from '@/composables/tags'

interface NodeRef {
  id: string
  name: string
  online: boolean
}

const props = defineProps<{ open: boolean; accountId: string; nodes: NodeRef[] }>()
const emit = defineEmits<{ 'update:open': [boolean]; created: [] }>()

const { t } = useI18n()
const namePattern = /^[a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?$/
const name = ref('')
const tags = ref<Tags>({})
const tagsValid = ref(true)
const nodeId = ref('')
const cpus = ref<number | null>(2)
const memoryGB = ref<number | null>(4)
const diskGB = ref<number | null>(20)
const image = ref('')
const deleteAfter = ref('')
const cascade = ref<ImageDefault | null>(null)
const busy = ref(false)
const error = ref('')

const nodeOptions = computed(() => props.nodes.map((n) => ({ value: n.id, label: n.online ? n.name : `${n.name} (${t('nodes.states.offline')})` })))
const defaultLabel = computed(() => {
  const effective = cascade.value?.effective
  if (effective) return t('images.defaultOption', { ref: effective.ref, source: defaultSourceLabel(effective.source, t) })
  return cascade.value?.configured?.unusable ? t('images.defaultOptionUnusable') : t('images.defaultOptionUnknown')
})
const memoryMB = computed(() => (memoryGB.value === null ? null : Math.round(memoryGB.value * 1024)))

const inRange = (v: number | null, min: number, max: number) => v !== null && Number.isInteger(v) && v >= min && v <= max
const problems = computed(() => ({
  name: namePattern.test(name.value) ? '' : t('vms.invalidName'),
  cpus: inRange(cpus.value, 1, 32) ? '' : t('vms.invalidRange', { min: 1, max: 32 }),
  memory: inRange(memoryMB.value, 512, 131072) ? '' : t('vms.invalidRange', { min: '0.5', max: 128 }),
  disk: inRange(diskGB.value, 10, 2048) ? '' : t('vms.invalidRange', { min: 10, max: 2048 }),
}))
const valid = computed(() => !Object.values(problems.value).some(Boolean) && tagsValid.value && !!nodeId.value)

watch(
  () => props.open,
  (o) => {
    if (!o) return
    name.value = ''
    tags.value = {}
    nodeId.value = props.nodes.find((n) => n.online)?.id ?? props.nodes[0]?.id ?? ''
    cpus.value = 2
    memoryGB.value = 4
    diskGB.value = 20
    image.value = ''
    deleteAfter.value = ''
    error.value = ''
    loadDefault()
  },
)

async function loadDefault() {
  const id = props.accountId
  cascade.value = null
  // Without images:image:list the dialog just says the default applies.
  const res = await api<ImageDefault>(`/api/accounts/${id}/image-default`).catch(() => null)
  if (props.accountId === id) cascade.value = res
}

async function create() {
  busy.value = true
  error.value = ''
  try {
    await api(`/api/accounts/${props.accountId}/vms`, {
      method: 'POST',
      body: JSON.stringify({
        name: name.value,
        nodeId: nodeId.value,
        cpus: cpus.value,
        memoryMB: memoryMB.value,
        diskGB: diskGB.value,
        ...(image.value ? { image: image.value } : {}),
        ...(deleteAfter.value.trim() ? { deleteAfter: deleteAfter.value.trim() } : {}),
        tags: tags.value,
      }),
    })
    emit('created')
    emit('update:open', false)
  } catch (e) {
    error.value = e instanceof Error ? e.message : String(e)
  } finally {
    busy.value = false
  }
}
</script>

<template>
  <Dialog :open="open" :title="t('vms.createTitle')" @update:open="(o) => !busy && emit('update:open', o)">
    <div class="form">
      <label>
        {{ t('vms.name') }}
        <TextInput v-model="name" :aria-label="t('vms.name')" :invalid="!!name && !!problems.name" />
      </label>
      <small v-if="name && problems.name" role="alert">{{ problems.name }}</small>
      <label>
        {{ t('images.image') }}
        <ImagePicker v-model="image" :account-id="accountId" :default-label="defaultLabel" />
      </label>
      <label>
        {{ t('vms.node') }}
        <Select v-model="nodeId" :options="nodeOptions" :aria-label="t('vms.node')" />
      </label>
      <label>
        {{ t('vms.cpu') }}
        <NumberInput v-model="cpus" :aria-label="t('vms.cpu')" :invalid="!!problems.cpus" />
      </label>
      <small v-if="problems.cpus" role="alert">{{ problems.cpus }}</small>
      <label>
        {{ t('vms.memory') }} (GB)
        <NumberInput v-model="memoryGB" :aria-label="t('vms.memory')" :invalid="!!problems.memory" />
      </label>
      <small v-if="problems.memory" role="alert">{{ problems.memory }}</small>
      <small v-else>{{ t('vms.memoryHint') }}</small>
      <label>
        {{ t('vms.disk') }} (GB)
        <NumberInput v-model="diskGB" :aria-label="t('vms.disk')" :invalid="!!problems.disk" />
      </label>
      <small v-if="problems.disk" role="alert">{{ problems.disk }}</small>
      <label>
        {{ t('vms.deleteAfter') }}
        <TextInput v-model="deleteAfter" :aria-label="t('vms.deleteAfter')" :placeholder="t('vms.deleteAfterNever')" />
      </label>
      <small>{{ t('vms.deleteAfterHint') }}</small>
      <span>{{ t('tags.title') }}</span>
      <TagsEditor v-model="tags" v-model:valid="tagsValid" />
    </div>
    <p v-if="error" role="alert">{{ error }}</p>
    <template #actions>
      <Button :disabled="busy" @click="emit('update:open', false)">{{ t('profile.cancel') }}</Button>
      <Button variant="accent" :disabled="busy || !valid" @click="create">{{ t('nodes.create') }}</Button>
    </template>
  </Dialog>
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
