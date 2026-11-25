<script setup lang="ts">
import { Button, Dialog } from '@asterism-dev/lumen'
import { useI18n } from 'vue-i18n'

import TagsEditor from '@/components/TagsEditor.vue'
import type { Tags } from '@/composables/tags'

defineProps<{ name: string; url: string; disabled?: boolean }>()
const tags = defineModel<Tags | null>({ required: true })
const emit = defineEmits<{ saved: [] }>()
const { t } = useI18n()
</script>

<template>
  <Dialog :open="!!tags" :title="t('tags.editTitle', { name })" @update:open="(o) => !o && (tags = null)">
    <TagsEditor
      v-if="tags"
      :model-value="tags"
      :url="url"
      :disabled="disabled"
      @update:model-value="
        (v) => {
          tags = v
          emit('saved')
        }
      "
    />
    <template #actions>
      <Button @click="tags = null">{{ t('tags.close') }}</Button>
    </template>
  </Dialog>
</template>
