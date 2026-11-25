<script setup lang="ts">
import { userTags, type Tags } from '@/composables/tags'
import { Tag } from '@/ui'

defineProps<{ tags: Tags | null | undefined }>()
</script>

<template>
  <Tag v-for="(val, k) in userTags(tags)" :key="k" class="tag-chip">{{ val ? `${k}=${val}` : k }}</Tag>
</template>

<style scoped>
.tag-chip {
  text-transform: none;
  letter-spacing: 0;
}
</style>
