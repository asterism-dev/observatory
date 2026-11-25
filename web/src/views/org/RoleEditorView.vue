<script setup lang="ts">
import { Button, Combobox, Textarea, TextInput } from '@asterism-dev/lumen'
import { computed, ref, watch, watchEffect } from 'vue'
import { useI18n } from 'vue-i18n'
import { useRoute, useRouter } from 'vue-router'

import { api } from '@/api'
import RuleEditor from '@/components/RuleEditor.vue'
import { useCrumbs } from '@/composables/useCrumbs'
import { useOrg } from '@/composables/useOrg'
import { editable, fromEditable, ruleProblem, type EditableRule, type Rule } from '@/composables/rules'
import { Card, Section, Tag } from '@/ui'

interface Role {
  id?: string
  key?: string
  name: string
  description?: string
  builtin?: boolean
  rules: Rule[]
  parents?: string[]
}

const { t } = useI18n()
const route = useRoute()
const router = useRouter()
const { org, can } = useOrg()

const roles = ref<Role[]>([])
const catalog = ref<string[]>([])
const name = ref('')
const description = ref('')
const parents = ref<string[]>([])
const rules = ref<(EditableRule & { uid: number })[]>([])
const addParent = ref('')
let nextUid = 0
const withUid = (r: Rule) => ({ ...editable(r), uid: nextUid++ })
const busy = ref(false)
const error = ref('')

const roleId = computed(() => route.params.roleId as string | undefined)
const current = computed(() => roles.value.find((r) => (r.key ?? r.id) === roleId.value))
const readonly = computed(() => !!current.value?.builtin || !can('role:write'))
const { setCrumbs } = useCrumbs()
watchEffect(() => {
  const label = roleId.value === 'new' ? t('roles.create') : current.value?.name
  if (label) setCrumbs(route.path, [{ label, to: route.path }])
})

const parentLabel = (p: string) => roles.value.find((r) => (r.key ?? r.id) === p)?.name ?? p
const parentOptions = computed(() =>
  roles.value
    .filter((r) => r.builtin || r.id !== roleId.value)
    .map((r) => ({ value: r.key ?? r.id!, label: r.name }))
    .filter((o) => !parents.value.includes(o.value)),
)
const invalid = computed(() => rules.value.some((r) => ruleProblem(fromEditable(r))))

const message = (e: unknown) => (e instanceof Error ? e.message : String(e))

async function load() {
  if (!org.value) return
  const id = org.value.id
  try {
    const base = `/api/orgs/${id}`
    const [rs, cat] = await Promise.all([api<Role[]>(`${base}/roles`), api<string[]>(`${base}/actions`)])
    // Org switched while loading.
    if (id !== org.value?.id) return
    roles.value = rs
    catalog.value = cat
    const r = rs.find((x) => (x.key ?? x.id) === roleId.value)
    name.value = r?.name ?? ''
    description.value = r?.description ?? ''
    parents.value = [...(r?.parents ?? [])]
    rules.value = (r?.rules ?? []).map(withUid)
    if (roleId.value !== 'new' && !r) error.value = t('roles.notFound')
  } catch (e) {
    if (id === org.value?.id) error.value = message(e)
  }
}

async function save() {
  busy.value = true
  error.value = ''
  const isNew = roleId.value === 'new'
  try {
    const body = { name: name.value.trim(), description: description.value, rules: rules.value.map(fromEditable), parents: parents.value }
    await api(`/api/orgs/${org.value?.id}/roles${isNew ? '' : `/${roleId.value}`}`, {
      method: isNew ? 'POST' : 'PUT',
      body: JSON.stringify(body),
    })
    await router.push(`/orgs/${org.value?.id}/roles`)
  } catch (e) {
    error.value = message(e)
  } finally {
    busy.value = false
  }
}

watch(
  [() => org.value?.id, roleId],
  () => {
    error.value = ''
    load()
  },
  { immediate: true },
)
</script>

<template>
  <template v-if="org">
    <p v-if="current?.builtin" class="muted">{{ t('roles.builtinNote') }}</p>
    <p class="muted">{{ t('roles.bindingsMoved') }} <router-link :to="`/orgs/${org.id}/accounts`">{{ t('nav.accounts') }}</router-link></p>
    <p v-if="error" role="alert">{{ error }}</p>

    <Section :label="t('nav.general')">
      <Card>
        <TextInput v-if="current?.builtin" :model-value="name" :aria-label="t('members.name')" disabled />
        <template v-else>
          <TextInput v-model="name" :placeholder="t('members.name')" :aria-label="t('members.name')" :disabled="readonly" />
          <Textarea v-model="description" :placeholder="t('roles.description')" :aria-label="t('roles.description')" :disabled="readonly" />
        </template>
      </Card>
    </Section>

    <Section v-if="!current?.builtin" :label="t('roles.parents')">
      <Card>
        <div v-if="parents.length" class="row">
          <Tag v-for="p in parents" :key="p">
            {{ parentLabel(p) }}
            <Button v-if="!readonly" size="sm" variant="ghost" :aria-label="t('roles.removeRule')" @click="parents = parents.filter((x) => x !== p)">x</Button>
          </Tag>
        </div>
        <Combobox
          v-if="!readonly"
          v-model="addParent"
          :items="parentOptions"
          :placeholder="t('roles.addParent')"
          @select="(v) => { parents = [...parents, v]; addParent = '' }"
        />
      </Card>
    </Section>

    <Section :label="t('roles.rules')">
      <Card v-for="(rule, i) in rules" :key="rule.uid">
        <RuleEditor :model-value="rule" :catalog="catalog" :disabled="readonly" />
        <p v-if="!readonly"><Button size="sm" variant="danger" @click="rules.splice(i, 1)">{{ t('roles.removeRule') }}</Button></p>
      </Card>
      <p v-if="!readonly"><Button @click="rules.push(withUid({ effect: 'allow', actions: [], resources: ['obs:*:${account}:*'] }))">{{ t('roles.addRule') }}</Button></p>
    </Section>

    <div class="row">
      <Button @click="router.push(`/orgs/${org.id}/roles`)">{{ t('roles.back') }}</Button>
      <Button v-if="!readonly" variant="accent" :disabled="busy || !name.trim() || invalid" @click="save">{{ t('org.save') }}</Button>
    </div>
  </template>
</template>

<style scoped>
.row {
  display: flex;
  flex-wrap: wrap;
  align-items: center;
  gap: 8px;
}
</style>
