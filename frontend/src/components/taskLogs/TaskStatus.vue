<template>
  <span class="inline-flex items-center gap-1 whitespace-nowrap rounded-full px-2 py-0.5 text-xs font-medium" :class="styles[status]">
    <Icon :name="icons[status]" size="xs" :stroke-width="2" />
    {{ t(`taskLogs.status.${status}`) }}
  </span>
</template>

<script setup lang="ts">
import { useI18n } from 'vue-i18n'
import Icon from '@/components/icons/Icon.vue'
import type { TaskLogStatus } from '@/api/taskLogs'

defineProps<{ status: TaskLogStatus }>()
const { t } = useI18n()
const icons = {
  queued: 'clock', running: 'sync', succeeded: 'checkCircle', failed: 'xCircle', cancelled: 'ban', expired: 'clock'
} as const
const styles = {
  queued: 'bg-amber-50 text-amber-800 dark:bg-amber-500/10 dark:text-amber-300',
  running: 'bg-blue-50 text-blue-700 dark:bg-blue-500/10 dark:text-blue-300',
  succeeded: 'bg-primary-50 text-primary-700 dark:bg-primary-500/10 dark:text-primary-300',
  failed: 'bg-red-50 text-red-700 dark:bg-red-500/10 dark:text-red-300',
  cancelled: 'bg-gray-100 text-gray-600 dark:bg-dark-700 dark:text-dark-200',
  expired: 'bg-orange-50 text-orange-700 dark:bg-orange-500/10 dark:text-orange-300'
}
</script>
