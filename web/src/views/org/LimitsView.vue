<script setup lang="ts">
import { Button } from '@asterism-dev/lumen'
import { ref, watch } from 'vue'
import { useI18n } from 'vue-i18n'

import { api } from '@/api'
import LimitFields, { type Limits } from '@/components/LimitFields.vue'
import { useMe } from '@/composables/useMe'
import { useOrg } from '@/composables/useOrg'
import { Card, Section } from '@/ui'

interface Named {
  id: string
  name: string
}
interface LimitsResponse {
  org: Limits
  accounts: Record<string, Limits>
}

const unlimited = (): Limits => ({ vcpu: null, ramMb: null, diskGb: null, vmCount: null, snapshotCount: null, imageStorageGb: null })

const { t } = useI18n()
const { me } = useMe()
const { org, can } = useOrg()

const orgLimits = ref<Limits>(unlimited())
const orgValid = ref(true)
const accounts = ref<(Named & { limits: Limits; valid: boolean })[]>([])
const busy = ref('')
const error = ref('')

async function refresh() {
  if (!org.value) return
  const id = org.value.id
  const base = `/api/orgs/${id}`
  try {
    const [ls, as] = await Promise.all([api<LimitsResponse>(`${base}/limits`), api<Named[]>(`${base}/accounts`)])
    // Org switched while loading.
    if (id !== org.value?.id) return
    orgLimits.value = ls.org
    accounts.value = as.map((x) => ({ id: x.id, name: x.name, limits: ls.accounts[x.id] ?? unlimited(), valid: true }))
  } catch (e) {
    if (id === org.value?.id) error.value = e instanceof Error ? e.message : String(e)
  }
}

async function save(key: string, url: string, limits: Limits) {
  busy.value = key
  error.value = ''
  try {
    await api(url, { method: 'PUT', body: JSON.stringify(limits) })
    await refresh()
  } catch (e) {
    error.value = e instanceof Error ? e.message : String(e)
  } finally {
    busy.value = ''
  }
}

watch(
  () => org.value?.id,
  () => {
    error.value = ''
    accounts.value = []
    refresh()
  },
  { immediate: true },
)
</script>

<template>
  <template v-if="org">
    <p v-if="error" role="alert">{{ error }}</p>
    <Section :label="t('limits.org')" :description="t('limits.orgHint')">
      <Card>
        <LimitFields v-model="orgLimits" v-model:valid="orgValid" :disabled="!me?.user.platformAdmin || !!busy" image-storage />
        <p v-if="me?.user.platformAdmin">
          <Button variant="accent" :disabled="!!busy || !orgValid" @click="save('org', `/api/orgs/${org.id}/limits`, orgLimits)">{{ t('org.save') }}</Button>
        </p>
      </Card>
    </Section>

    <Section v-if="accounts.length" :label="t('limits.accounts')">
      <Card v-for="row in accounts" :key="row.id">
        <strong class="mono">{{ row.name }}</strong>
        <LimitFields v-model="row.limits" v-model:valid="row.valid" :disabled="!can('limit:set') || !!busy" />
        <p v-if="can('limit:set')">
          <Button variant="accent" :disabled="!!busy || !row.valid" @click="save(row.id, `/api/accounts/${row.id}/limits`, row.limits)">
            {{ t('org.save') }}
          </Button>
        </p>
      </Card>
    </Section>
  </template>
</template>
