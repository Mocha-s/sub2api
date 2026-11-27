<template>
  <div v-if="status" class="space-y-0.5 text-xs leading-4 text-gray-600 dark:text-dark-300">
    <div class="flex items-center gap-2">
      <span class="inline-flex items-center gap-1 font-semibold" :class="levelClass[status.level]">
        <span aria-hidden="true" class="h-1.5 w-1.5 rounded-full bg-current"></span>
        {{ t(`modelPlaza.status.${status.level}`) }}
      </span>
      <time v-if="updatedTime" :datetime="status.updated_at" class="text-gray-500 dark:text-dark-400">
        {{ t('modelPlaza.status.updated', { time: updatedTime }) }}
      </time>
    </div>
    <div v-if="states.length || status.success_rate != null" class="flex items-center gap-1.5">
      <div v-if="states.length" role="img" :aria-label="historyLabel" class="flex h-3 min-w-0 items-end gap-[2px]">
        <span v-for="(state, i) in states" :key="i" aria-hidden="true" class="w-1.5 rounded-sm" :class="barClass[state]"></span>
      </div>
      <span v-if="states.length && status.history?.kind === 'tasks'" class="whitespace-nowrap">
        {{ t('modelPlaza.status.successCount', { ok: states.filter(s => s === 'ok').length, total: states.length }) }}
      </span>
      <span v-else-if="status.success_rate != null">
        {{ t('modelPlaza.status.rate', { rate: status.success_rate }) }}
      </span>
    </div>
    <div v-if="details" class="text-gray-500 dark:text-dark-400">{{ details }}</div>
  </div>
  <span v-else class="text-xs text-gray-500 dark:text-dark-400">{{ t('common.noData') }}</span>
</template>

<script setup lang="ts">
import { computed } from 'vue'
import { useI18n } from 'vue-i18n'
import type { PlazaModelStatus } from '@/api/modelPlaza'

const props = defineProps<{ status?: PlazaModelStatus }>()
const { t, locale } = useI18n()
const levelClass = {
  ok: 'text-emerald-700 dark:text-emerald-400',
  degraded: 'text-amber-700 dark:text-amber-400',
  down: 'text-rose-700 dark:text-rose-400'
}
const barClass = {
  ok: 'h-3 bg-emerald-600 dark:bg-emerald-400',
  degraded: 'h-2 bg-amber-600 dark:bg-amber-400',
  down: 'h-1.5 bg-rose-600 dark:bg-rose-400',
  unknown: 'h-0.5 bg-gray-400 dark:bg-dark-400'
}
const states = computed(() => props.status?.history?.states.slice(-20) ?? [])
const historyLabel = computed(() => t('modelPlaza.status.oldestFirst', {
  states: states.value.map(s => t(`modelPlaza.status.${s}`)).join(' · ')
}))
const updatedTime = computed(() => {
  const date = new Date(props.status?.updated_at ?? '')
  return Number.isNaN(date.getTime()) ? '' : date.toLocaleTimeString(locale.value, { hour: '2-digit', minute: '2-digit' })
})
const details = computed(() => {
  const status = props.status
  if (!status) return ''
  const parts = []
  const kind = states.value.length && status.history?.kind
  if (kind) parts.push(t(`modelPlaza.status.${kind}`, { count: states.value.length }))
  if (kind !== 'tasks' && status.success_rate != null && status.window_minutes > 0) {
    const minutes = status.window_minutes
    parts.push(minutes % 60 === 0
      ? t('modelPlaza.status.windowHours', { n: minutes / 60 })
      : t('modelPlaza.status.windowMinutes', { n: minutes }))
  }
  if (status.completion_seconds != null) {
    const seconds = Math.round(status.completion_seconds)
    const duration = seconds >= 60
      ? t('modelPlaza.status.minutesSeconds', { m: Math.floor(seconds / 60), s: seconds % 60 })
      : t('modelPlaza.status.seconds', { s: seconds })
    parts.push(t(`modelPlaza.status.${status.completion_statistic ?? 'duration'}`, { duration }))
  }
  return parts.join(' · ')
})
</script>
