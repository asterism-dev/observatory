<script setup lang="ts">
import { Button, Select } from '@asterism-dev/lumen'
import { X } from '@lucide/vue'
import { computed, ref, watch } from 'vue'
import { useI18n } from 'vue-i18n'

import { api } from '@/api'
import type { EnvVar } from '@/composables/env'
import { refLabel, type RecipeRef } from '@/composables/images'
import type { Integration } from '@/composables/integrations'

const refs = defineModel<RecipeRef[]>({ required: true })
const props = defineProps<{ accountId: string; disabled?: boolean }>()

const { t } = useI18n()
const candidates = ref<RecipeRef[]>([])
const picked = ref('')

const options = computed(() =>
  candidates.value.filter((c) => !refs.value.some((r) => refLabel(r) === refLabel(c))).map((c) => ({ value: refLabel(c), label: refLabel(c) })),
)

async function load() {
  const [env, igs] = await Promise.all([
    api<{ vars: EnvVar[] }>(`/api/accounts/${props.accountId}/env`).then((r) => r.vars, () => []),
    api<{ integrations: Integration[] }>(`/api/accounts/${props.accountId}/integrations`).then((r) => r.integrations, () => []),
  ])
  candidates.value = [
    ...env.filter((v) => v.kind === 'secret').map((v) => ({ kind: 'secret' as const, name: v.name })),
    ...[...new Set(igs.map((v) => v.kind))].map((k) => ({ kind: 'integration' as const, name: k })),
  ]
}

function add() {
  const c = candidates.value.find((x) => refLabel(x) === picked.value)
  if (c) refs.value = [...refs.value, c]
  picked.value = ''
}

watch(() => props.accountId, load, { immediate: true })
</script>

<template>
  <div class="refs">
    <span v-for="r in refs" :key="refLabel(r)" class="refs__item">
      <code>{{ refLabel(r) }}</code>
      <button v-if="!disabled" type="button" class="refs__remove" :aria-label="t('images.removeRef')" @click="refs = refs.filter((x) => refLabel(x) !== refLabel(r))"><X :size="13" /></button>
    </span>
    <span v-if="!refs.length" class="muted">{{ t('images.noRefs') }}</span>
    <span v-if="!disabled && options.length" class="refs__add">
      <Select v-model="picked" :options="options" :placeholder="t('images.addRef')" :aria-label="t('images.addRef')" />
      <Button size="sm" :disabled="!picked" @click="add">{{ t('images.add') }}</Button>
    </span>
  </div>
</template>

<style scoped>
.refs {
  display: flex;
  flex-wrap: wrap;
  align-items: center;
  gap: 8px;
}
.refs__item {
  display: inline-flex;
  align-items: center;
  gap: 4px;
  padding: 2px 6px;
  border: 1px solid var(--border);
  border-radius: var(--radius);
  font-family: var(--font-mono);
  font-size: 0.75rem;
}
.refs__remove {
  display: inline-flex;
  padding: 0;
  border: 0;
  background: none;
  color: var(--muted);
  cursor: pointer;
}
.refs__remove:hover {
  color: var(--text);
}
.refs__add {
  display: inline-flex;
  gap: 6px;
}
</style>
