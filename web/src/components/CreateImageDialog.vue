<script setup lang="ts">
import { Button, Dialog, Textarea, TextInput } from '@asterism-dev/lumen'
import { computed, ref, watch } from 'vue'
import { useI18n } from 'vue-i18n'

import { api } from '@/api'
import TagsEditor from '@/components/TagsEditor.vue'
import type { Tags } from '@/composables/tags'

const props = defineProps<{ open: boolean; accountId: string }>()
const emit = defineEmits<{ 'update:open': [boolean]; created: [string] }>()

const { t } = useI18n()
const namePattern = /^[a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?$/
const name = ref('')
const description = ref('')
const tags = ref<Tags>({})
const tagsValid = ref(true)
const busy = ref(false)
const error = ref('')

const nameValid = computed(() => namePattern.test(name.value))

watch(
  () => props.open,
  (o) => {
    if (!o) return
    name.value = ''
    description.value = ''
    tags.value = {}
    error.value = ''
  },
)

async function create() {
  busy.value = true
  error.value = ''
  try {
    const res = await api<{ id: string }>(`/api/accounts/${props.accountId}/images`, {
      method: 'POST',
      body: JSON.stringify({ name: name.value, description: description.value.trim(), tags: tags.value }),
    })
    emit('update:open', false)
    emit('created', res.id)
  } catch (e) {
    error.value = e instanceof Error ? e.message : String(e)
  } finally {
    busy.value = false
  }
}
</script>

<template>
  <Dialog :open="open" :title="t('images.createTitle')" @update:open="(o) => !busy && emit('update:open', o)">
    <div class="form">
      <label>
        {{ t('images.name') }}
        <TextInput v-model="name" :aria-label="t('images.name')" :invalid="!!name && !nameValid" />
      </label>
      <small v-if="name && !nameValid" role="alert">{{ t('vms.invalidName') }}</small>
      <label>
        {{ t('images.description') }}
        <Textarea v-model="description" :aria-label="t('images.description')" />
      </label>
      <span>{{ t('tags.title') }}</span>
      <TagsEditor v-model="tags" v-model:valid="tagsValid" />
    </div>
    <p v-if="error" role="alert">{{ error }}</p>
    <template #actions>
      <Button :disabled="busy" @click="emit('update:open', false)">{{ t('profile.cancel') }}</Button>
      <Button variant="accent" :disabled="busy || !nameValid || !tagsValid" @click="create">{{ t('images.create') }}</Button>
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
