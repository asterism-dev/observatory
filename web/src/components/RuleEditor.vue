<script setup lang="ts">
import { Button, Combobox, SegmentedControl, Select, TextInput } from '@asterism-dev/lumen'
import { X } from '@lucide/vue'
import { computed, ref } from 'vue'
import { useI18n } from 'vue-i18n'

import { actionOptions, CONDITION_KEYS, fromEditable, OPERATORS, QUANTIFIERS, resourceSuggestions, ruleProblem, type EditableRule } from '@/composables/rules'
import { Tag } from '@/ui'

const rule = defineModel<EditableRule>({ required: true })
const props = defineProps<{ catalog: string[]; disabled?: boolean }>()

const { t } = useI18n()
const searches = ref<Record<string, string>>({})
const rowKeys = new WeakMap<object, number>()
let nextKey = 0
const rowKey = (c: object) => {
  if (!rowKeys.has(c)) rowKeys.set(c, nextKey++)
  return rowKeys.get(c)
}
const picks = ref({ actions: '', resources: '' })

const effectOptions = computed(() => [
  { value: 'allow' as const, label: t('roles.allow') },
  { value: 'deny' as const, label: t('roles.deny') },
])
const opOptions = OPERATORS.map((o) => ({ value: o, label: o }))
const quantifierOptions = computed(() => [{ value: 'none', label: t('rules.single') }, ...QUANTIFIERS.map((q) => ({ value: q, label: q }))])
const lists = computed(() => [
  { field: 'actions' as const, label: t('rules.actions'), pool: actionOptions(props.catalog) },
  { field: 'resources' as const, label: t('rules.resources'), pool: resourceSuggestions(rule.value.actions) },
])
const problem = computed(() => ruleProblem(fromEditable(rule.value)))

// Combobox filters are the caller's job; the typed text is offered as a pick so free-form values work.
function suggestions(pool: string[], key: string) {
  const q = (searches.value[key] ?? '').trim()
  const hits = pool.filter((v) => v.toLowerCase().includes(q.toLowerCase())).slice(0, 50)
  if (q && !pool.includes(q)) hits.unshift(q)
  return hits.map((v) => ({ value: v, label: v }))
}

function add(field: 'actions' | 'resources', v: string) {
  if (!rule.value[field].includes(v)) rule.value[field].push(v)
  picks.value[field] = searches.value[field] = ''
}
</script>

<template>
  <div class="rule">
    <SegmentedControl v-model="rule.effect" :options="effectOptions" :disabled="disabled" />
    <div v-for="list in lists" :key="list.field" class="rule__list">
      <span>{{ list.label }}</span>
      <div class="row">
        <Tag v-for="v in rule[list.field]" :key="v">
          <span class="mono">{{ v }}</span>
          <button v-if="!disabled" type="button" class="chip-x" :aria-label="t('rules.remove', { value: v })" @click="rule[list.field] = rule[list.field].filter((x) => x !== v)"><X :size="11" /></button>
        </Tag>
        <Combobox
          v-if="!disabled"
          v-model="picks[list.field]"
          v-model:search="searches[list.field]"
          :items="suggestions(list.pool, list.field)"
          :placeholder="t('rules.add')"
          :aria-label="list.label"
          @select="(v) => add(list.field, v)"
        />
      </div>
    </div>
    <small class="muted">{{ t('rules.resourceHint') }}</small>
    <div class="rule__list">
      <span>{{ t('rules.conditions') }}</span>
      <div v-for="(c, i) in rule.conditions" :key="rowKey(c)" class="row">
        <Select v-model="c.op" :options="opOptions" :disabled="disabled" :aria-label="t('rules.operator')" />
        <Combobox
          v-model="c.key"
          v-model:search="searches[`k${rowKey(c)}`]"
          :items="suggestions(CONDITION_KEYS, `k${rowKey(c)}`)"
          :placeholder="t('rules.key')"
          :aria-label="t('rules.key')"
          :disabled="disabled"
        />
        <TextInput v-model="c.values" :placeholder="t('rules.values')" :aria-label="t('rules.values')" :disabled="disabled" />
        <Select
          :model-value="c.quantifier || 'none'"
          :options="quantifierOptions"
          :disabled="disabled"
          :aria-label="t('rules.quantifier')"
          @update:model-value="(q) => (c.quantifier = q === 'none' ? '' : String(q))"
        />
        <Button v-if="!disabled" size="sm" variant="ghost" @click="rule.conditions.splice(i, 1)">{{ t('roles.removeRule') }}</Button>
      </div>
      <p v-if="!disabled">
        <Button size="sm" @click="rule.conditions.push({ op: 'StringEquals', key: '', values: '', quantifier: '' })">{{ t('rules.addCondition') }}</Button>
      </p>
    </div>
    <small v-if="problem" role="alert">{{ t(`rules.problem.${problem.code}`, { value: problem.value ?? '' }) }}</small>
  </div>
</template>

<style scoped>
.rule {
  display: grid;
  gap: 8px;
}
.rule__list {
  display: grid;
  gap: 4px;
}
.row {
  display: flex;
  flex-wrap: wrap;
  align-items: center;
  gap: 8px;
}
.chip-x {
  display: inline-grid;
  place-items: center;
  padding: 0;
  border: 0;
  background: none;
  color: inherit;
  cursor: pointer;
}
</style>
