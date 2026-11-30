<script setup lang="ts">
import { Wallet } from '@lucide/vue'
import { useI18n } from 'vue-i18n'

import SettingsLayout from '@/components/SettingsLayout.vue'
import { useAccount } from '@/composables/useAccount'
import { useSettingsNav } from '@/composables/useSettingsNav'

const { t } = useI18n()
const { account } = useAccount()
const { accountTabs } = useSettingsNav()
</script>

<template>
  <SettingsLayout :icon="Wallet" :title="t('nav.accountSettings')" :subtitle="account?.name ?? ''" :tabs="accountTabs" />
</template>
