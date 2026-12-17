<template>
  <div class="space-y-3 text-sm text-gray-800 dark:text-dark-100 [overflow-wrap:anywhere]">
    <button type="button" class="flex max-w-full items-center gap-2 text-left font-mono text-xs text-gray-600 hover:text-primary-700 dark:text-dark-300 dark:hover:text-primary-300" :title="t('taskLogs.copyTaskId')" @click="copyToClipboard(row.task_id)">
      {{ row.task_id }} <Icon name="copy" size="sm" class="shrink-0" />
    </button>
    <div class="flex flex-wrap items-center gap-x-6 gap-y-2 rounded-xl bg-gray-50 px-3 py-2 text-gray-600 dark:bg-dark-900 dark:text-dark-300">
      <div class="flex items-center gap-2">
        {{ t('taskLogs.columns.status') }}
        <TaskStatus :status="row.status" />
      </div>
      <div class="flex items-center gap-2">
        {{ t('taskLogs.columns.duration') }}
        <span class="flex items-center gap-1 font-medium text-gray-900 dark:text-gray-100">
          <Icon name="clock" size="sm" />{{ formatTaskDuration(taskDurationMs(row, now)) }}
        </span>
      </div>
      <span v-if="data?.upstream_status_code" class="font-mono text-xs">HTTP {{ data.upstream_status_code }}</span>
    </div>
    <p v-if="loading" role="status" class="py-8 text-center">{{ t('taskLogs.loadingJsonLog') }}</p>
    <div v-else-if="error" role="alert" class="flex flex-wrap items-center gap-2 text-red-700 dark:text-red-300">
      {{ error }}
      <button type="button" class="font-medium underline underline-offset-2" @click="load">{{ t('common.tryAgain') }}</button>
    </div>
    <template v-else-if="data">
      <div class="flex gap-6 border-b border-gray-200 dark:border-dark-700">
        <button
          v-for="item in ['rawJson', 'diagnostics']" :key="item"
          type="button" :aria-pressed="tab === item"
          class="border-b-2 py-2.5 font-medium"
          :class="tab === item ? 'border-primary-600 text-primary-700 dark:border-primary-400 dark:text-primary-300' : 'border-transparent text-gray-500 hover:text-gray-800 dark:text-dark-300 dark:hover:text-white'"
          @click="tab = item"
        >{{ t('taskLogs.' + item) }}</button>
      </div>
      <div class="space-y-1 text-xs text-gray-500 dark:text-dark-300">
        <p>{{ t('taskLogs.requestBodySanitized') }}</p>
        <p v-if="data.request_body_truncated" class="text-amber-700 dark:text-amber-300">{{ t('taskLogs.requestBodyTruncated') }}</p>
        <p v-if="!data.request_body">{{ t('taskLogs.requestBodyUnavailable') }}</p>
        <p v-if="data.upstream_response_body_truncated" class="text-amber-700 dark:text-amber-300">{{ t('taskLogs.upstreamResponseTruncated') }}</p>
        <p v-if="!data.upstream_response_body">{{ t('taskLogs.upstreamResponseUnavailable') }}</p>
      </div>
      <TaskJsonViewer v-if="tab === 'rawJson'" :data="data" />
      <div v-else class="space-y-4">
        <dl class="grid grid-cols-[auto_minmax(0,1fr)] gap-x-5 gap-y-2">
          <dt>{{ t('taskLogs.model') }}</dt><dd>{{ row.model }}</dd>
          <template v-if="providerStatus">
            <dt>{{ t('taskLogs.providerStatus') }}</dt><dd>{{ providerStatus }}</dd>
          </template>
          <template v-if="failure">
            <dt>{{ t('taskLogs.error') }}</dt><dd class="text-red-700 dark:text-red-300">{{ failure }}</dd>
          </template>
          <template v-if="row.prompt">
            <dt>{{ t('taskLogs.prompt') }}</dt><dd tabindex="0" class="max-h-28 overflow-auto whitespace-pre-wrap">{{ row.prompt }}</dd>
          </template>
        </dl>
        <TaskJsonViewer v-if="data.request_body" :data="data.request_body" :title="t('taskLogs.requestBody')" />
        <TaskJsonViewer v-if="data.upstream_response_body" :data="data.upstream_response_body" :title="t('taskLogs.upstreamResponseBody')" />
      </div>
    </template>
  </div>
</template>

<script setup lang="ts">
import { computed, onBeforeUnmount, onMounted, ref } from 'vue'
import { useI18n } from 'vue-i18n'
import Icon from '@/components/icons/Icon.vue'
import TaskJsonViewer from './TaskJsonViewer.vue'
import TaskStatus from './TaskStatus.vue'
import { useClipboard } from '@/composables/useClipboard'
import { formatTaskDuration, taskDurationMs } from '@/utils/taskLog'
import { fetchImageTaskDiagnostics, fetchVideoTaskDiagnostics, type ImageTaskDiagnostics, type VideoTaskDiagnostics, type TaskLog } from '@/api/taskLogs'

const props = defineProps<{ row: TaskLog; now: number }>()
const { t } = useI18n()
const { copyToClipboard } = useClipboard()
const tab = ref('rawJson')
const data = ref<ImageTaskDiagnostics | VideoTaskDiagnostics>()
const providerStatus = computed(() => data.value && 'provider_status' in data.value && data.value.provider_status)
const failure = computed(() => (data.value && 'error_message' in data.value && data.value.error_message) || props.row.error_message)
const loading = ref(false)
const error = ref('')
const controller = new AbortController()

async function load() {
  loading.value = true
  error.value = ''
  try {
    const fetch = props.row.type === 'video' ? fetchVideoTaskDiagnostics : fetchImageTaskDiagnostics
    const result = await fetch(props.row.task_id, controller.signal)
    if (controller.signal.aborted) return
    if (result.task_id === props.row.task_id) data.value = result
    else error.value = t('taskLogs.jsonLogLoadFailed')
  } catch (e) {
    if (!controller.signal.aborted) error.value = (e as { message?: string })?.message || t('taskLogs.jsonLogLoadFailed')
  } finally {
    loading.value = false
  }
}
onMounted(load)
onBeforeUnmount(() => controller.abort())
</script>
