<script setup lang="ts">
import { Button, Dialog, NumberInput, TextInput } from '@asterism-dev/lumen'
import { computed, ref, watch } from 'vue'
import { useI18n } from 'vue-i18n'

import { api } from '@/api'
import TagsEditor from '@/components/TagsEditor.vue'
import type { Tags } from '@/composables/tags'

const props = defineProps<{ open: boolean; accountId: string }>()
const emit = defineEmits<{ 'update:open': [boolean]; created: [] }>()

const { t } = useI18n()
const name = ref('')
const tags = ref<Tags>({})
const tagsValid = ref(true)
const sizeGB = ref<number | null>(10)
const busy = ref(false)
const error = ref('')

const nameInvalid = computed(() => !/^[a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?$/.test(name.value))
const sizeInvalid = computed(() => sizeGB.value === null || !Number.isInteger(sizeGB.value) || sizeGB.value < 1 || sizeGB.value > 4096)

watch(
  () => props.open,
  (o) => {
    if (!o) return
    name.value = ''
    tags.value = {}
    sizeGB.value = 10
    error.value = ''
  },
)

async function create() {
  busy.value = true
  error.value = ''
  try {
    await api(`/api/accounts/${props.accountId}/disks`, {
      method: 'POST',
      body: JSON.stringify({
        name: name.value,
        sizeGB: sizeGB.value,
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
  <Dialog :open="open" :title="t('disks.createTitle')" @update:open="(o) => !busy && emit('update:open', o)">
    <div class="form">
      <label>
        {{ t('disks.name') }}
        <TextInput v-model="name" :aria-label="t('disks.name')" :invalid="!!name && nameInvalid" />
      </label>
      <small v-if="name && nameInvalid" role="alert">{{ t('disks.invalidName') }}</small>
      <label>
        {{ t('disks.size') }}
        <NumberInput v-model="sizeGB" :aria-label="t('disks.size')" />
      </label>
      <small v-if="sizeInvalid" role="alert">{{ t('disks.invalidSize') }}</small>
      <span>{{ t('tags.title') }}</span>
      <TagsEditor v-model="tags" v-model:valid="tagsValid" />
    </div>
    <p v-if="error" role="alert">{{ error }}</p>
    <template #actions>
      <Button :disabled="busy" @click="emit('update:open', false)">{{ t('profile.cancel') }}</Button>
      <Button variant="accent" :disabled="busy || nameInvalid || sizeInvalid || !tagsValid" @click="create">{{ t('devices.create') }}</Button>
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
