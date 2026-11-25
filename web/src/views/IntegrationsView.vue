<script setup lang="ts">
import { Button } from '@asterism-dev/lumen'
import { Plug, Plus } from '@lucide/vue'
import { ref, watch } from 'vue'
import { useI18n } from 'vue-i18n'

import { api } from '@/api'
import ConnectIntegrationDialog from '@/components/ConnectIntegrationDialog.vue'
import IntegrationIcon from '@/components/IntegrationIcon.vue'
import { connectable, kindLabels, shownAccount, statusLabel, statusTone, type Integration, type IntegrationKind } from '@/composables/integrations'
import { tagOwner } from '@/composables/tags'
import { memberNames, useAccount } from '@/composables/useAccount'
import { useMe } from '@/composables/useMe'
import { Page, ResourceList, ResourceRow, Section, Tag } from '@/ui'

const { t } = useI18n()
const { account, can } = useAccount()
const { me } = useMe()

const items = ref<Integration[]>([])
const names = ref<Record<string, string>>({})
const error = ref('')
const formOpen = ref(false)
const loaded = ref(false)
const connectKind = ref<IntegrationKind>('github')
const kinds = Object.keys(kindLabels) as IntegrationKind[]

const canConnect = (k: IntegrationKind) => can('integrations:integration:set') && connectable(items.value, k, me.value?.user.id ?? '')

function openConnect(k: IntegrationKind) {
  connectKind.value = k
  formOpen.value = true
}

async function refresh() {
  if (!account.value) return
  const id = account.value.id
  try {
    const [res, ns] = await Promise.all([api<{ integrations: Integration[] }>(`/api/accounts/${id}/integrations`), memberNames(account.value.orgId)])
    if (id !== account.value?.id) return
    items.value = res.integrations
    names.value = ns
    loaded.value = true
  } catch (e) {
    if (id === account.value?.id) error.value = e instanceof Error ? e.message : String(e)
  }
}

watch(
  () => account.value?.id,
  () => {
    error.value = ''
    items.value = []
    loaded.value = false
    refresh()
  },
  { immediate: true },
)
</script>

<template>
  <Page v-if="account" :icon="Plug" :title="t('nav.integrations')" :subtitle="t('integrations.subtitle')">
    <p v-if="error" role="alert">{{ error }}</p>
    <Section :label="`${t('integrations.connectedTitle')} · ${items.length}`">
      <ResourceList :count="items.length" :empty="loaded ? t(items.length ? 'integrations.empty' : 'integrations.emptyText') : ''">
        <ResourceRow v-for="v in items" :key="v.id" :title="kindLabels[v.kind]" :meta="shownAccount(v) || '—'" :tone="statusTone(v)" :to="`/accounts/${account.id}/integrations/${v.id}`">
          <template #title><IntegrationIcon :kind="v.kind" /> {{ kindLabels[v.kind] }}</template>
          <template #tags>
            <Tag v-if="tagOwner(v.tags)">{{ t('integrations.personal', { name: names[tagOwner(v.tags)!] ?? tagOwner(v.tags) }) }}</Tag>
            <Tag>{{ t(`integrations.mode_${v.mode}`) }}</Tag>
            <Tag :tone="statusTone(v)" :title="v.status === 'expired' ? v.lastError : undefined">{{ statusLabel(v, t) }}</Tag>
          </template>
        </ResourceRow>
      </ResourceList>
    </Section>
    <Section :label="`${t('integrations.availableTitle')} · ${kinds.length}`">
      <ResourceList :count="kinds.length">
        <ResourceRow v-for="k in kinds" :key="k" :title="kindLabels[k]" :meta="t(`integrations.about_${k}`)">
          <template #title><IntegrationIcon :kind="k" /> {{ kindLabels[k] }}</template>
          <template v-if="items.some((v) => v.kind === k)" #tags>
            <Tag tone="success">{{ t('integrations.connectedTag') }}</Tag>
          </template>
          <template v-if="canConnect(k)" #actions>
            <Button size="sm" :icon="Plus" @click="openConnect(k)">{{ t('integrations.connect') }}</Button>
          </template>
        </ResourceRow>
      </ResourceList>
    </Section>

    <ConnectIntegrationDialog v-model:open="formOpen" :account-id="account.id" :items="items" :replacing="null" :initial-kind="connectKind" @saved="refresh" @conflict="refresh" />
  </Page>
</template>
