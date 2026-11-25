<script setup lang="ts">
import { Button, Checkbox, Dialog, Textarea, TextInput } from '@asterism-dev/lumen'
import { computed, ref, watch } from 'vue'
import { useI18n } from 'vue-i18n'

import { api, ApiError } from '@/api'
import TagsEditor from '@/components/TagsEditor.vue'
import { invalidHost, parseHosts, type EnvVar } from '@/composables/env'
import { useAccount } from '@/composables/useAccount'
import { userTags, type Tags } from '@/composables/tags'

const props = defineProps<{ open: boolean; accountId: string; editing: EnvVar | null }>()
const emit = defineEmits<{ 'update:open': [boolean]; saved: []; conflict: [] }>()

const { t } = useI18n()
const name = ref('')
const value = ref('')
const secret = ref(false)
const tags = ref<Tags>({})
const tagsValid = ref(true)
const busy = ref(false)
const error = ref('')
const hostsText = ref('')
const confirmUnbind = ref(false)

const lockedSecret = computed(() => props.editing?.kind === 'secret')
const hosts = computed(() => parseHosts(hostsText.value))
const wasBound = computed(() => (props.editing?.hosts.length ?? 0) > 0)
const hostsChanged = computed(() => !props.editing || hosts.value.join('\n') !== [...props.editing.hosts].sort().join('\n'))
const tooMany = computed(() => secret.value && hosts.value.length > 10)
const { can } = useAccount()
const canTag = computed(() => can('secrets:env:tag'))
const badHost = computed(() => (secret.value ? invalidHost(hosts.value) : undefined))
const unbinding = computed(() => secret.value && wasBound.value && hosts.value.length === 0)
const firstBinding = computed(() => secret.value && !wasBound.value && hosts.value.length > 0)

watch(
  () => props.open,
  (o) => {
    if (!o) return
    error.value = ''
    confirmUnbind.value = false
    hostsText.value = props.editing?.hosts.join('\n') ?? ''
    name.value = props.editing?.name ?? ''
    value.value = props.editing?.value ?? ''
    secret.value = props.editing ? props.editing.kind === 'secret' : false
    tags.value = userTags(props.editing?.tags)
  },
)

async function save() {
  if (unbinding.value && !confirmUnbind.value) {
    confirmUnbind.value = true
    return
  }
  busy.value = true
  error.value = ''
  const kind = secret.value ? 'secret' : 'env'
  try {
    if (props.editing) {
      const body: Record<string, unknown> = { name: name.value.trim(), kind }
      if (value.value !== '' || !lockedSecret.value) body.value = value.value
      if (secret.value && hostsChanged.value) body.hosts = hosts.value
      await api(`/api/accounts/${props.accountId}/env/${props.editing.id}`, { method: 'PATCH', body: JSON.stringify(body) })
      if (canTag.value && JSON.stringify(tags.value) !== JSON.stringify(userTags(props.editing.tags)))
        await api(`/api/accounts/${props.accountId}/env/${props.editing.id}/tags`, { method: 'PUT', body: JSON.stringify({ tags: tags.value }) })
    } else {
      await api(`/api/accounts/${props.accountId}/env`, {
        method: 'POST',
        body: JSON.stringify({ name: name.value.trim(), value: value.value, kind, ...(secret.value ? { hosts: hosts.value } : {}), tags: tags.value }),
      })
    }
    emit('saved')
    emit('update:open', false)
  } catch (e) {
    error.value = e instanceof Error ? e.message : String(e)
    if (e instanceof ApiError && e.status === 409) emit('conflict')
  } finally {
    busy.value = false
  }
}
</script>

<template>
  <Dialog :open="open" :title="editing ? t('env.editTitle') : t('env.addTitle')" @update:open="(o) => !busy && emit('update:open', o)">
    <TextInput v-model="name" :aria-label="t('env.name')" :placeholder="t('env.name')" />
    <Textarea
      v-model="value"
      :class="{ masked: secret }"
      spellcheck="false"
      :aria-label="t('env.value')"
      :placeholder="lockedSecret ? t('env.unchanged') : t('env.value')"
    />
    <Checkbox :model-value="secret" :disabled="lockedSecret" @update:model-value="(v) => (secret = v === true)">
      {{ t('env.makeSecret') }}
    </Checkbox>
    <template v-if="secret">
      <Textarea
        v-model="hostsText"
        spellcheck="false"
        :aria-label="t('env.hosts')"
        :placeholder="t('env.hostsPlaceholder')"
        @update:model-value="confirmUnbind = false"
      />
      <small>{{ t('env.hostsHint') }}</small>
      <p v-if="badHost" role="alert">{{ t('env.hostInvalid', { host: badHost }) }}</p>
      <p v-if="tooMany" role="alert">{{ t('env.hostsTooMany') }}</p>
      <p v-if="firstBinding && editing">{{ t('env.restartNote') }}</p>
      <p v-if="confirmUnbind" role="alert">{{ t('env.unbindBody') }}</p>
    </template>
    <span>{{ t('tags.title') }}</span>
    <TagsEditor v-model="tags" v-model:valid="tagsValid" :disabled="!canTag" />
    <p v-if="error" role="alert">{{ error }}</p>
    <template #actions>
      <Button :disabled="busy" @click="emit('update:open', false)">{{ t('profile.cancel') }}</Button>
      <Button variant="accent" :disabled="busy || !name.trim() || !tagsValid || !!badHost || tooMany" @click="save">{{ confirmUnbind ? t('env.unbindConfirm') : t('env.save') }}</Button>
    </template>
  </Dialog>
</template>

<style scoped>
.masked {
  -webkit-text-security: disc;
}
</style>
