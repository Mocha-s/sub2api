<template>
  <div class="details space-y-5 text-sm text-gray-900 dark:text-gray-100">
    <p v-if="loading" role="status" class="text-gray-500 dark:text-dark-300">{{ t('taskLogs.loadingDetail') }}</p>
    <div v-else-if="failed" role="alert" class="flex flex-wrap items-center gap-2 rounded-lg bg-amber-50 p-3 text-amber-800 dark:bg-amber-500/10 dark:text-amber-200">
      {{ t('taskLogs.detailFailed') }}
      <button type="button" class="font-medium underline underline-offset-2" @click="load">{{ t('common.tryAgain') }}</button>
    </div>
    <p v-else-if="supportedRow && (!detail || (!Object.keys(detail.request).length && !Object.keys(detail.billing).length))" class="text-gray-500 dark:text-dark-300">
      {{ t('taskLogs.partialDetail') }}
    </p>
    <section v-for="section in sections" :key="section.title">
      <h4 class="mb-1 text-base font-semibold">{{ t(section.title) }}</h4>
      <dl class="grid gap-x-8 sm:grid-cols-2">
        <div
          v-for="field in section.fields" :key="field.label"
          class="field" :class="{ 'sm:col-span-2': field.wide }"
        >
          <dt>{{ t(field.label) }}</dt>
          <dd :class="{
            'font-semibold text-primary-700 dark:text-primary-300': field.label === 'taskLogs.finalCost',
            'text-red-700 dark:text-red-300': field.label === 'taskLogs.errorReason'
          }">{{ field.value }}</dd>
        </div>
        <div v-if="section.title === 'taskLogs.parameters' && row.prompt" class="field sm:col-span-2">
          <dt>{{ t(row.type === 'batch_image' ? 'taskLogs.taskName' : 'taskLogs.prompt') }}</dt>
          <dd tabindex="0" class="max-h-32 overflow-y-auto whitespace-pre-wrap pr-2 leading-relaxed focus-visible:ring-2 focus-visible:ring-primary-500">{{ row.prompt }}</dd>
        </div>
      </dl>
    </section>
    <button type="button" class="flex max-w-full items-center gap-2 text-left text-gray-500 hover:text-primary-700 dark:text-dark-300 dark:hover:text-primary-300" :title="t('taskLogs.copyTaskId')" @click="copyToClipboard(row.task_id)">
      <span class="shrink-0">{{ t('taskLogs.columns.taskId') }}</span>
      <span class="break-all font-mono text-xs">{{ row.task_id }}</span>
      <Icon name="copy" size="sm" class="shrink-0" />
    </button>
  </div>
</template>

<script setup lang="ts">
import { computed, onBeforeUnmount, ref, watch } from 'vue'
import { useI18n } from 'vue-i18n'
import { fetchTaskLogDetail, type TaskLog, type TaskLogDetail } from '@/api/taskLogs'
import Icon from '@/components/icons/Icon.vue'
import { useClipboard } from '@/composables/useClipboard'
import { formatDateTime } from '@/utils/format'
import { billingModeTranslationKeys, formatTaskDuration, formatTaskUSD, supportsTaskDetail, taskCostLabel, taskDurationMs } from '@/utils/taskLog'

const props = defineProps<{ admin: boolean; row: TaskLog; now: number }>()
const { t } = useI18n()
const { copyToClipboard } = useClipboard()
const detail = ref<TaskLogDetail>()
const loading = ref(false)
const failed = ref(false)
const supportedRow = computed(() => supportsTaskDetail(props.row) ? props.row : undefined)
let request: AbortController | undefined

async function load() {
  request?.abort()
  detail.value = undefined
  failed.value = false
  const row = supportedRow.value
  if (!row) return
  const controller = new AbortController()
  request = controller
  loading.value = true
  try {
    const result = await fetchTaskLogDetail(props.admin, row.type, row.task_id, controller.signal)
    if (controller.signal.aborted) return
    if (result.task_id !== row.task_id || !result.request || !result.billing) {
      failed.value = true
      return
    }
    detail.value = result
  } catch {
    if (!controller.signal.aborted) failed.value = true
  } finally {
    if (!controller.signal.aborted) loading.value = false
  }
}

watch([
  () => props.row.status, () => props.row.cost_usd, () => props.row.cost_known, () => props.row.settlement_state
], load, { immediate: true })
onBeforeUnmount(() => request?.abort())

const seconds = (n?: number) => n == null ? undefined : `${n}s`
const count = (n?: number) => n === 0 ? t('taskLogs.noReferences') : n
const detailCostLabel = (row: TaskLog) =>
  taskCostLabel(row) === 'taskLogs.estimate' ? 'taskLogs.batchCost' : taskCostLabel(row)

interface Field { label: string; value?: number | string; wide?: boolean }
function section(title: string, fields: Field[]) {
  return { title, fields: fields.filter(field => field.value != null && field.value !== '') }
}

const sections = computed(() => {
  const row = props.row
  const params = detail.value?.request ?? {}
  const bill = detail.value?.billing ?? {}
  const mode = bill.billing_mode
  return [
    section('taskLogs.parameters', [
      { label: 'taskLogs.model', value: row.model },
      { label: 'taskLogs.resolution', value: params.resolution || row.resolution },
      { label: 'taskLogs.aspectRatio', value: params.aspect_ratio },
      { label: 'taskLogs.seconds', value: seconds(params.seconds ?? row.seconds) },
      { label: 'taskLogs.imageCount', value: count(params.image_count) },
      { label: 'taskLogs.videoCount', value: count(params.video_count) },
      { label: 'taskLogs.audioCount', value: count(params.audio_count) },
      { label: 'taskLogs.columns.type', value: t(`taskLogs.types.${row.type}`) },
      { label: 'taskLogs.columns.platform', value: row.platform },
      { label: 'taskLogs.requestMode', value: row.request_mode && t(`taskLogs.requestModes.${row.request_mode}`) },
      { label: 'taskLogs.itemCount', value: row.item_count },
      { label: 'taskLogs.successCount', value: row.item_count == null ? undefined : row.success_count ?? 0 },
      { label: 'taskLogs.failCount', value: row.fail_count }
    ]),
    section('taskLogs.billing', [
      { label: 'taskLogs.billingMode', value: mode && (Object.prototype.hasOwnProperty.call(billingModeTranslationKeys, mode) ? t(billingModeTranslationKeys[mode]) : mode) },
      { label: bill.generated_unit_price_usd != null ? 'taskLogs.referencePrice' : 'taskLogs.unitPrice', value: formatTaskUSD(bill.unit_price_usd) },
      { label: 'taskLogs.generatedPrice', value: formatTaskUSD(bill.generated_unit_price_usd) },
      { label: 'taskLogs.grossCost', value: formatTaskUSD(bill.gross_cost_usd) },
      { label: 'taskLogs.multiplier', value: bill.rate_multiplier == null ? undefined : `${bill.rate_multiplier}×` },
      { label: 'taskLogs.billingSeconds', value: seconds(bill.billing_seconds) },
      { label: 'taskLogs.referenceSeconds', value: seconds(bill.reference_video_seconds) },
      { label: 'taskLogs.billingSource', value: bill.billing_source && t(`taskLogs.sources.${bill.billing_source}`) },
      { label: 'taskLogs.billingModel', value: bill.billing_model, wide: true },
      { label: 'taskLogs.initialCost', value: formatTaskUSD(bill.initial_cost_usd) },
      bill.final_cost_usd != null
        ? { label: 'taskLogs.finalCost', value: formatTaskUSD(bill.final_cost_usd) }
        : { label: detailCostLabel(row), value: row.cost_known !== true ? '—' : formatTaskUSD(row.cost_usd) }
    ]),
    section('taskLogs.execution', [
      { label: 'taskLogs.columns.submittedAt', value: formatDateTime(row.submitted_at) },
      { label: 'taskLogs.columns.finishedAt', value: formatDateTime(row.finished_at) },
      { label: 'taskLogs.columns.duration', value: formatTaskDuration(taskDurationMs(row, props.now)) },
      { label: 'taskLogs.rawStatus', value: row.raw_status },
      { label: 'taskLogs.columns.user', value: props.admin ? row.user_email || row.user_id : undefined },
      { label: 'taskLogs.errorReason', value: [row.error_code, row.error_message].filter(Boolean).join(' · '), wide: true }
    ])
  ]
})
</script>

<style scoped>
.field {
  @apply grid min-w-0 grid-cols-[7rem_minmax(0,1fr)] gap-2 border-b border-gray-100 py-2 dark:border-dark-700;
}
dt {
  @apply text-gray-500 dark:text-dark-300;
}
dd {
  @apply tabular-nums;
  overflow-wrap: anywhere;
}
</style>
