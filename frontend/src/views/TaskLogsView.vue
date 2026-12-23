<template>
  <AppLayout>
    <div class="task-logs space-y-4 text-sm text-gray-800 dark:text-dark-100" :class="{ admin }">
      <div class="card filters">
        <DateRangePicker v-model:start-date="startDate" v-model:end-date="endDate" @change="setDateRange" />
        <Select v-model="filters.type" :aria-label="t('taskLogs.columns.type')" :options="typeOptions" @change="reload" />
        <Select v-model="filters.status" :aria-label="t('taskLogs.columns.status')" :options="statusOptions" @change="reload" />
        <Select
          v-if="admin"
          :model-value="filters.user_id"
          :options="userOptions"
          :placeholder="t('admin.usage.userFilter')"
          :aria-label="t('admin.usage.userFilter')"
          :search-placeholder="t('admin.usage.searchUserPlaceholder')"
          remote clearable
          :loading="userSearchLoading"
          @search="searchUsers"
          @change="selectUser"
        />
        <input
          v-model.trim="draft.platform" type="search" class="input"
          :placeholder="t('taskLogs.columns.platform')" :aria-label="t('taskLogs.columns.platform')" @keyup.enter="reload"
        />
        <input
          v-model.trim="draft.task_id" type="search" class="input task-search"
          :placeholder="t('taskLogs.columns.taskId')" :aria-label="t('taskLogs.columns.taskId')" @keyup.enter="reload"
        />
        <div class="filter-actions flex items-center gap-2">
          <button type="button" class="btn btn-primary flex-1" @click="reload">
            <Icon name="search" size="sm" />{{ t('common.search') }}
          </button>
          <button type="button" class="btn btn-ghost px-2" @click="resetFilters">{{ t('taskLogs.reset') }}</button>
        </div>
      </div>

      <section ref="list" class="card scroll-mt-20" :aria-busy="loading" :aria-label="t('taskLogs.title')">
        <div class="summary grid items-center gap-3 px-4 py-3 sm:px-5">
          <div class="flex items-center gap-2">
            <h2 class="font-semibold">{{ t('taskLogs.pageSummary') }}</h2>
            <strong class="text-xl font-semibold tabular-nums">{{ loading || listError ? '—' : rows.length }}</strong>
          </div>
          <div v-if="rows.length && !loading && !listError" class="legend flex flex-wrap items-center gap-x-5 gap-y-2" :aria-label="t('taskLogs.pageSummary')">
            <div v-for="stat in stats" :key="stat.status" class="flex items-center gap-1.5 text-xs text-gray-600 dark:text-dark-300">
              <span class="h-2 w-2 rounded-full" :class="stat.color"></span>
              <span>{{ t(`taskLogs.status.${stat.status}`) }}</span>
              <strong class="text-sm font-semibold tabular-nums text-gray-900 dark:text-dark-100">{{ stat.count }}</strong>
            </div>
          </div>
          <button type="button" class="btn btn-secondary btn-sm col-start-2 row-start-1 justify-self-end sm:col-start-3" :disabled="loading" @click="load()">
            <Icon name="refresh" size="sm" :class="{ 'motion-safe:animate-spin': loading }" />{{ t('common.refresh') }}
          </button>
        </div>

        <div v-if="loading" role="status" class="space-y-5 border-t border-gray-100 p-5 dark:border-dark-700">
          <span class="sr-only">{{ t('common.loading') }}</span>
          <div v-for="n in 4" :key="n" class="space-y-2 motion-safe:animate-pulse">
            <div class="h-4 w-3/4 rounded bg-gray-100 dark:bg-dark-700"></div>
            <div class="h-3 w-1/2 rounded bg-gray-100 dark:bg-dark-700"></div>
          </div>
        </div>
        <div v-else-if="listError" role="alert" class="grid justify-items-center gap-3 py-14">
          <Icon name="exclamationCircle" size="xl" class="text-red-500" />
          <p>{{ listError }}</p>
          <button type="button" class="btn btn-secondary" @click="load()">{{ t('common.tryAgain') }}</button>
        </div>
        <div v-else-if="!rows.length" class="grid justify-items-center gap-2 px-4 py-14 text-center">
          <Icon name="inbox" size="xl" class="text-gray-400 dark:text-dark-400" />
          <h3 class="font-semibold">{{ t('taskLogs.empty') }}</h3>
          <p class="text-gray-500 dark:text-dark-300">{{ t('taskLogs.emptyHelp') }}</p>
        </div>
        <template v-else>
          <div class="task-grid headings sticky top-16 z-10 bg-gray-50 py-3 text-xs font-medium text-gray-600 dark:bg-dark-800 dark:text-dark-300">
            <span>{{ t('taskLogs.identity') }}</span>
            <span>{{ t('taskLogs.classification') }}</span>
            <span v-if="admin">{{ t('taskLogs.columns.user') }}</span>
            <span>{{ t('taskLogs.columns.status') }}</span>
            <span>{{ t('taskLogs.cost') }}</span>
            <span>{{ t('taskLogs.time') }}</span>
            <span class="text-right">{{ t('common.actions') }}</span>
          </div>
          <ul class="task-list">
            <li v-for="row in rows" :key="row.type + row.task_id" class="task-grid task-row py-4 hover:bg-gray-50/70 dark:hover:bg-dark-700/40">
              <div class="identity flex min-w-0 items-center gap-3">
                <div class="task-icon flex h-10 w-10 shrink-0 items-center justify-center rounded-xl bg-gray-100 text-gray-600 dark:bg-dark-700 dark:text-dark-200" aria-hidden="true">
                  <Icon v-if="row.type !== 'image'" :name="row.type === 'video' ? 'play' : 'grid'" />
                  <svg v-else class="h-5 w-5" fill="none" stroke="currentColor" stroke-width="1.5" viewBox="0 0 24 24">
                    <rect x="3" y="4" width="18" height="16" rx="2" />
                    <path stroke-linejoin="round" d="m3 16 5-5 5 5 3-3 5 5" />
                    <circle cx="15.5" cy="9" r="1.5" />
                  </svg>
                </div>
                <div class="min-w-0">
                  <h3 class="truncate font-semibold text-gray-900 dark:text-gray-100" :title="row.model">{{ row.model || t(`taskLogs.types.${row.type}`) }}</h3>
                  <button
                    type="button" class="mt-1 flex max-w-full items-center gap-1.5 font-mono text-xs text-primary-700 hover:underline dark:text-primary-300"
                    :title="row.task_id + ' · ' + t(admin && supportsTaskDetail(row) ? 'taskLogs.openJsonLog' : 'taskLogs.copyTaskId')"
                    :aria-label="t(admin && supportsTaskDetail(row) ? 'taskLogs.openJsonLog' : 'taskLogs.copyTaskId') + ' ' + row.task_id"
                    @click="openTaskJson(row)"
                  >
                    <span class="truncate">{{ row.task_id }}</span>
                    <Icon :name="admin && supportsTaskDetail(row) ? 'terminal' : 'copy'" size="xs" class="shrink-0" />
                  </button>
                </div>
              </div>
              <div class="classification">
                <span>{{ t(`taskLogs.types.${row.type}`) }}</span>
                <span class="secondary truncate" :title="row.platform">{{ row.platform }}</span>
                <span v-if="taskListSummary(row, t)" class="secondary truncate" :title="taskListSummary(row, t)">
                  {{ taskListSummary(row, t) }}
                </span>
              </div>
              <div v-if="admin" class="owner min-w-0">
                <span class="block truncate" :title="row.user_email">{{ row.user_email || row.user_id }}</span>
                <span v-if="row.user_email && row.user_id" class="secondary">#{{ row.user_id }}</span>
              </div>
              <div class="state min-w-0" :title="row.raw_status">
                <span v-if="row.type === 'batch_image' && row.status === 'succeeded' && (row.fail_count ?? 0) > 0" class="inline-flex rounded-full bg-amber-50 px-2 py-0.5 text-xs font-medium text-amber-800 dark:bg-amber-500/10 dark:text-amber-300">
                  {{ t('taskLogs.batchFailedCount', { count: row.fail_count }) }}
                </span>
                <TaskStatus v-else :status="row.status" />
                <div v-if="isTaskActive(row) || row.status === 'succeeded'" class="mt-1 flex max-w-28 items-center gap-2 text-xs tabular-nums text-gray-500 dark:text-dark-300">
                  <div
                    class="h-1.5 flex-1 overflow-hidden rounded bg-gray-100 dark:bg-dark-600"
                    role="progressbar" :aria-label="t('taskLogs.columns.progress')"
                    aria-valuemin="0" aria-valuemax="100" :aria-valuenow="row.progress"
                  >
                    <div class="h-full bg-primary-500" :style="{ width: row.progress + '%' }"></div>
                  </div>
                  {{ row.progress }}%
                </div>
                <p v-if="row.error_message || row.error_code" class="mt-1 line-clamp-3 text-xs text-red-700 [overflow-wrap:anywhere] dark:text-red-300" :title="row.error_message">{{ row.error_message || row.error_code }}</p>
              </div>
              <div class="cost min-w-0 [overflow-wrap:anywhere]">
                <span class="font-medium tabular-nums">{{ row.cost_known !== true ? '—' : formatTaskUSD(row.cost_usd) }}</span>
                <button v-if="canSettle(row, admin)" type="button" class="mt-1 flex items-center text-left text-xs text-primary-700 hover:underline dark:text-primary-300" :title="t('admin.usage.videoSettlement')" :aria-label="t('admin.usage.videoSettlement') + ' · ' + t(taskCostLabel(row))" @click="settleRow = row">
                  {{ t(taskCostLabel(row)) }}<Icon name="chevronRight" size="xs" class="shrink-0" />
                </button>
                <span v-else class="secondary">{{ t(taskCostLabel(row)) }}</span>
              </div>
              <div class="time tabular-nums">
                <time :datetime="row.submitted_at" :title="formatDateTime(row.submitted_at)">{{ shortDate(row.submitted_at) }}</time>
                <span class="secondary flex items-center gap-1">
                  <Icon name="clock" size="xs" /><span class="sr-only">{{ t('taskLogs.columns.duration') }}</span>{{ formatTaskDuration(taskDurationMs(row, now)) }}
                </span>
              </div>
              <div class="actions flex flex-wrap items-center justify-end gap-1">
                <button v-if="row.type !== 'batch_image' && hasResultLink(row)" type="button" class="action" :title="t('taskLogs.preview')" @click="openResult(row)">
                  <Icon name="eye" size="sm" /><span class="sr-only">{{ t('taskLogs.preview') }}</span>
                </button>
                <button v-if="hasResultLink(row)" type="button" class="action" :title="t('taskLogs.download')" :disabled="!!busyId" @click="downloadResult(row)">
                  <span v-if="busyId === row.task_id">{{ t('taskLogs.downloading') }}{{ downloadProgress }}</span>
                  <template v-else><Icon name="download" size="sm" /><span class="sr-only">{{ t('taskLogs.download') }}</span></template>
                </button>
                <button type="button" class="btn btn-sm ml-1 min-h-8 bg-primary-50 text-primary-700 hover:bg-primary-100 dark:bg-primary-500/10 dark:text-primary-300 dark:hover:bg-primary-500/20" @click="openDetail(row)">
                  {{ t('taskLogs.view') }}
                </button>
              </div>
            </li>
          </ul>
          <Pagination
            v-if="total > 0" class="rounded-b-2xl" :total="total" :page="page" :page-size="pageSize"
            :page-size-options="[10, 20, 50, 100]" @update:page="onPageChange" @update:pageSize="onPageSizeChange"
          />
        </template>
      </section>
    </div>

    <BaseDialog :show="!!detailRow" :title="t('taskLogs.detailTitle')" width="wide" @close="closeDetail">
      <TaskLogDetails v-if="detailRow" :key="detailRow.type + detailRow.task_id" :row="detailRow" :admin="admin" :now="now" />
      <template #footer>
        <button type="button" class="btn btn-secondary" @click="closeDetail">{{ t('common.close') }}</button>
      </template>
    </BaseDialog>

    <BaseDialog :show="!!previewRow" :title="t(previewRow?.type === 'video' ? 'taskLogs.videoPreview' : 'taskLogs.imagePreview')" width="wide" @close="closeDetail">
      <div v-if="previewRow" class="space-y-4 text-sm">
        <p v-if="previewLoading" role="status" class="py-8 text-center">{{ t('taskLogs.loadingMedia') }}{{ previewProgress }}</p>
        <p v-if="previewError" role="alert" class="rounded bg-red-50 p-3 text-red-700 dark:bg-red-950 dark:text-red-300">{{ previewError }}</p>
        <video v-if="resultUrl && previewRow.type === 'video'" :src="resultUrl" controls playsinline class="max-h-[60vh] w-full rounded bg-black" @error="previewError = t('taskLogs.playbackFailed')"></video>
        <img v-if="resultUrl && previewRow.type === 'image'" :src="resultUrl" :alt="previewRow.prompt || t('taskLogs.types.image')" class="max-h-[60vh] w-full rounded object-contain" />
        <div v-if="previewRow.type === 'image' && hasResultLink(previewRow) && (previewRow.success_count ?? 0) > 1" class="flex items-center justify-center gap-3">
          <button type="button" class="btn btn-secondary" :disabled="previewLoading || imageIndex === 0" @click="loadPreview(previewRow, imageIndex - 1)">{{ t('taskLogs.previousImage') }}</button>
          <span>{{ imageIndex + 1 }} / {{ previewRow.success_count }}</span>
          <button type="button" class="btn btn-secondary" :disabled="previewLoading || imageIndex + 1 >= (previewRow.success_count ?? 0)" @click="loadPreview(previewRow, imageIndex + 1)">{{ t('common.next') }}</button>
        </div>
      </div>
      <template #footer>
        <button v-if="previewRow && previewError && !resultUrl" type="button" class="btn btn-secondary" @click="loadPreview(previewRow, imageIndex)">{{ t('common.tryAgain') }}</button>
        <button v-if="previewRow && hasResultLink(previewRow)" type="button" class="btn btn-primary" :disabled="!!busyId || previewLoading" @click="downloadResult(previewRow, imageIndex)">{{ busyId === previewRow.task_id ? `${t('taskLogs.downloading')}${downloadProgress}` : t('taskLogs.download') }}</button>
        <button type="button" class="btn btn-ghost" @click="closeDetail">{{ t('common.close') }}</button>
      </template>
    </BaseDialog>

    <BaseDialog v-if="admin" :show="!!jsonLogRow" :title="t('taskLogs.jsonLogTitle')" width="wide" @close="closeTaskJson">
      <TaskLogDiagnostics v-if="jsonLogRow" :key="jsonLogRow.type + jsonLogRow.task_id" :row="jsonLogRow" :now="now" />
      <template #footer>
        <button type="button" class="btn btn-ghost" @click="closeTaskJson">{{ t('common.close') }}</button>
      </template>
    </BaseDialog>

    <VideoSettlementModal v-if="admin" :row="settleRow" @close="settleRow = null" @done="load()" />
  </AppLayout>
</template>

<script setup lang="ts">
import { computed, onBeforeUnmount, onMounted, reactive, ref, watch } from 'vue'
import { useI18n } from 'vue-i18n'
import { saveAs } from 'file-saver'
import type { AxiosProgressEvent } from 'axios'
import AppLayout from '@/components/layout/AppLayout.vue'
import Icon from '@/components/icons/Icon.vue'
import Pagination from '@/components/common/Pagination.vue'
import Select, { type SelectOption } from '@/components/common/Select.vue'
import DateRangePicker from '@/components/common/DateRangePicker.vue'
import BaseDialog from '@/components/common/BaseDialog.vue'
import TaskStatus from '@/components/taskLogs/TaskStatus.vue'
import TaskLogDiagnostics from '@/components/taskLogs/TaskLogDiagnostics.vue'
import TaskLogDetails from '@/components/taskLogs/TaskLogDetails.vue'
import VideoSettlementModal from '@/components/taskLogs/VideoSettlementModal.vue'
import { useAppStore } from '@/stores/app'
import { useClipboard } from '@/composables/useClipboard'
import { formatDateLocalInput as localDate, formatDateTime } from '@/utils/format'
import { downloadBatchImages, fetchImageContent, fetchVideoContent, listTaskLogs, type TaskLog, type TaskLogStatus } from '@/api/taskLogs'
import { searchUsers as searchUsageUsers, type SimpleUser } from '@/api/admin/usage'
import {
  canSettle,
  formatTaskUSD,
  supportsTaskDetail,
  formatTaskDuration,
  hasResultLink,
  isTaskActive,
  taskDurationMs,
  taskListSummary,
  taskCostLabel
} from '@/utils/taskLog'

const props = withDefaults(defineProps<{ admin?: boolean }>(), { admin: false })

const { t } = useI18n()
const appStore = useAppStore()
const { copyToClipboard } = useClipboard()

const draft = reactive({ platform: '', task_id: '' })
const list = ref<HTMLElement>()
const listError = ref('')
const lastDay = ref(true)
const shortDate = (date: string) => formatDateTime(date, {
  month: '2-digit', day: '2-digit', hour: '2-digit', minute: '2-digit', second: '2-digit', hour12: false
})
const DAY_MS = 24 * 60 * 60 * 1000

const loading = ref(false)
const rows = ref<TaskLog[]>([])
const total = ref(0)
const page = ref(1)
const pageSize = ref(20)
const now = ref(Date.now())
// 默认近 24 小时，与 DateRangePicker 的默认预设标签一致。
const startDate = ref(localDate(new Date(Date.now() - DAY_MS)))
const endDate = ref(localDate(new Date()))
const filters = reactive({ type: '', status: '', platform: '', task_id: '', user_id: undefined as number | undefined })
const userResults = ref<SimpleUser[]>([])
const selectedUser = ref<SelectOption | null>(null)
const userSearchLoading = ref(false)
let userSearchSequence = 0
const userOptions = computed<SelectOption[]>(() => {
  const options: SelectOption[] = userResults.value.map(user => ({
    value: user.id,
    label: user.email + (user.deleted ? `（${t('admin.usage.userDeletedBadge')}）` : '')
  }))
  if (selectedUser.value && !options.some(option => option.value === selectedUser.value?.value)) {
    options.unshift(selectedUser.value)
  }
  return options
})

async function searchUsers(keyword: string) {
  const sequence = ++userSearchSequence
  const query = keyword.trim()
  userResults.value = []
  userSearchLoading.value = false
  if (!props.admin || !query) return
  userSearchLoading.value = true
  try {
    const users = await searchUsageUsers(query)
    if (sequence === userSearchSequence) {
      userResults.value = users.sort((a, b) => Number(a.deleted) - Number(b.deleted))
    }
  } catch {
    if (sequence === userSearchSequence) userResults.value = []
  } finally {
    if (sequence === userSearchSequence) userSearchLoading.value = false
  }
}

function selectUser(value: SelectOption['value'], option: SelectOption | null) {
  ++userSearchSequence
  userSearchLoading.value = false
  filters.user_id = typeof value === 'number' ? value : undefined
  selectedUser.value = option
  userResults.value = []
  reload()
}

const detailRow = ref<TaskLog | null>(null)
const jsonLogRow = ref<TaskLog | null>(null)
const previewRow = ref<TaskLog | null>(null)
const settleRow = ref<TaskLog | null>(null)
const resultUrl = ref('')
const previewLoading = ref(false)
const previewError = ref('')
const previewProgress = ref('')
const downloadProgress = ref('')
const imageIndex = ref(0)
let previewRequest: AbortController | undefined
let listRequest: AbortController | undefined
let downloadRequest: AbortController | undefined
let previewBlob: Blob | undefined
const busyId = ref('')

const statusColors: Record<TaskLogStatus, string> = {
  queued: 'bg-amber-500', running: 'bg-blue-500', succeeded: 'bg-primary-500',
  failed: 'bg-red-500', cancelled: 'bg-gray-400', expired: 'bg-orange-500'
}
const statuses = Object.keys(statusColors) as TaskLogStatus[]
const stats = computed(() => statuses.map(status => ({
  status, count: rows.value.filter(row => row.status === status).length, color: statusColors[status]
})))

const typeOptions = computed(() => [
  { value: '', label: t('taskLogs.allTypes') },
  { value: 'video', label: t('taskLogs.types.video') },
  { value: 'image', label: t('taskLogs.types.image') },
  { value: 'batch_image', label: t('taskLogs.types.batch_image') }
])
const statusOptions = computed(() => [
  { value: '', label: t('taskLogs.allStatuses') },
  ...statuses.map((s) => ({ value: s, label: t(`taskLogs.status.${s}`) }))
])

const errorText = (e: unknown, fallback: string) => (e as { message?: string })?.message || fallback

async function load(silent = false) {
  if (silent && listRequest) return
  listRequest?.abort()
  const request = new AbortController()
  listRequest = request
  if (!silent) {
    loading.value = true
    listError.value = ''
  }
  const end = new Date(`${endDate.value}T00:00:00`)
  end.setDate(end.getDate() + 1)
  const current = Date.now()
  try {
    const res = await listTaskLogs(!!props.admin, {
      page: page.value,
      page_size: pageSize.value,
      type: filters.type || undefined,
      status: filters.status || undefined,
      platform: filters.platform || undefined,
      task_id: filters.task_id || undefined,
      user_id: props.admin && filters.user_id ? filters.user_id : undefined,
      start: lastDay.value ? new Date(current - DAY_MS).toISOString() : new Date(`${startDate.value}T00:00:00`).toISOString(),
      end: lastDay.value ? new Date(current).toISOString() : end.toISOString()
    }, request.signal)
    if (request.signal.aborted) return
    rows.value = res.items
    total.value = res.total
    now.value = Date.now()
    if (detailRow.value) {
      detailRow.value = rows.value.find(row => row.type === detailRow.value?.type && row.task_id === detailRow.value?.task_id) ?? detailRow.value
    }
  } catch (e) {
    if (!silent && !request.signal.aborted) {
      rows.value = []
      total.value = 0
      listError.value = (e as { status?: number })?.status === 403 ? t('taskLogs.forbidden') : t('taskLogs.loadFailed')
    }
  } finally {
    if (listRequest === request) {
      listRequest = undefined
      loading.value = false
    }
  }
}

function setDateRange(range: { preset: string | null }) {
  lastDay.value = range.preset === 'last24Hours'
  reload()
}

function resetFilters() {
  draft.platform = ''
  draft.task_id = ''
  filters.type = ''
  filters.status = ''
  lastDay.value = true
  startDate.value = localDate(new Date(Date.now() - DAY_MS))
  endDate.value = localDate(new Date())
  selectUser(null, null)
}
function reload() {
  Object.assign(filters, draft)
  closeDetail()
  closeTaskJson()
  page.value = 1
  void load()
}
function onPageChange(p: number) {
  list.value?.scrollIntoView?.()
  page.value = p
  void load()
}
function onPageSizeChange(size: number) {
  list.value?.scrollIntoView?.()
  pageSize.value = size
  reload()
}

function clearPreview() {
  previewRequest?.abort()
  previewRequest = undefined
  previewLoading.value = false
  previewError.value = ''
  previewProgress.value = ''
  if (resultUrl.value) URL.revokeObjectURL(resultUrl.value)
  resultUrl.value = ''
  previewBlob = undefined
}
function closeTaskJson() {
  jsonLogRow.value = null
}
function openTaskJson(row: TaskLog) {
  if (!props.admin || !supportsTaskDetail(row)) {
    copyToClipboard(row.task_id)
    return
  }
  closeDetail()
  jsonLogRow.value = row
}
function closeDetail() {
  detailRow.value = null
  previewRow.value = null
  clearPreview()
}
function openDetail(row: TaskLog) {
  closeTaskJson()
  closeDetail()
  detailRow.value = row
}
function openResult(row: TaskLog) {
  if (row.type === 'batch_image') {
    void downloadResult(row)
    return
  }
  closeTaskJson()
  closeDetail()
  previewRow.value = row
  void loadPreview(row, 0)
}
async function loadPreview(row: TaskLog, index: number) {
  clearPreview()
  imageIndex.value = index
  const request = new AbortController()
  previewRequest = request
  previewLoading.value = true
  try {
    const blob = row.type === 'video'
      ? await fetchVideoContent(props.admin, row.task_id, request.signal, event => { if (!request.signal.aborted) previewProgress.value = transferProgress(event) })
      : await fetchImageContent(props.admin, row.task_id, index, request.signal, event => { if (!request.signal.aborted) previewProgress.value = transferProgress(event) })
    if (request.signal.aborted) return
    previewBlob = blob
    resultUrl.value = URL.createObjectURL(blob)
  } catch (e) {
    if (!request.signal.aborted) {
      previewError.value = errorText(e, t('taskLogs.resultFailed'))
      appStore.showError(previewError.value)
    }
  } finally {
    if (previewRequest === request) previewLoading.value = false
  }
}
function transferProgress(event: AxiosProgressEvent) {
  return event.total
    ? ` ${Math.min(100, Math.round(event.loaded * 100 / event.total))}%`
    : ` ${(event.loaded / 1024 / 1024).toFixed(1)} MB`
}
async function downloadResult(row: TaskLog, index = 0) {
  if (busyId.value) return
  busyId.value = row.task_id
  downloadProgress.value = ''
  const request = new AbortController()
  downloadRequest = request
  try {
    if (row.type === 'batch_image') {
      const zip = await downloadBatchImages(props.admin, row.task_id, request.signal)
      if (request.signal.aborted) return
      saveAs(zip, `${row.task_id}.zip`)
    } else {
      const blob = previewRow.value?.task_id === row.task_id && previewRow.value.type === row.type && imageIndex.value === index && previewBlob
        ? previewBlob
        : row.type === 'video'
          ? await fetchVideoContent(props.admin, row.task_id, request.signal, event => { if (!request.signal.aborted) downloadProgress.value = transferProgress(event) })
          : await fetchImageContent(props.admin, row.task_id, index, request.signal, event => { if (!request.signal.aborted) downloadProgress.value = transferProgress(event) })
      if (request.signal.aborted) return
      const extensions: Record<string, string> = { 'image/png': 'png', 'image/jpeg': 'jpg', 'image/webp': 'webp', 'image/gif': 'gif', 'image/avif': 'avif', 'video/mp4': 'mp4', 'video/webm': 'webm' }
      const extension = extensions[blob.type.split(';')[0]] ?? (row.type === 'video' ? 'mp4' : 'bin')
      saveAs(blob, `${row.task_id}${row.type === 'image' ? `-${index + 1}` : ''}.${extension}`)
    }
    appStore.showSuccess(t('taskLogs.downloadStarted'))
  } catch (e) {
    if (!request.signal.aborted) appStore.showError(errorText(e, t('taskLogs.resultFailed')))
  } finally {
    if (downloadRequest === request) {
      busyId.value = ''
      downloadRequest = undefined
    }
  }
}

watch(() => props.admin, () => {
  downloadRequest?.abort()
  busyId.value = ''
  settleRow.value = null
  rows.value = []
  total.value = 0
  resetFilters()
})

// 有未完成任务或正在查看费用时，每 10 秒静默刷新当前页（与后端轮询间隔一致）。
let timer: number | undefined
onMounted(() => {
  void load()
  timer = window.setInterval(() => {
    now.value = Date.now()
    if (!document.hidden && (detailRow.value || rows.value.some(isTaskActive))) void load(true)
  }, 10_000)
})
onBeforeUnmount(() => {
  ++userSearchSequence
  window.clearInterval(timer)
  listRequest?.abort()
  downloadRequest?.abort()
  closeTaskJson()
  clearPreview()
})
</script>

<style scoped>
.task-logs {
  container-type: inline-size;
}
.task-logs button:focus-visible {
  @apply outline outline-2 outline-offset-2 outline-primary-600 dark:outline-primary-400;
}
.filters {
  @apply grid grid-cols-2 items-center gap-2 p-3 sm:gap-3 sm:p-4;
}
.filters :deep(.date-picker-trigger) {
  @apply h-[42px] w-full rounded-xl;
}
.filters :deep(.date-picker-value) {
  @apply flex-1 truncate text-left;
}
.filters :deep(.date-picker-dropdown) {
  min-width: min(320px, calc(100vw - 56px));
}
.filters :deep(.date-picker-field) {
  min-width: 0;
}
.filters .input {
  @apply min-w-0 placeholder:text-gray-500 dark:placeholder:text-dark-400;
}
.filter-actions, .legend, .filters > :first-child, .admin .task-search {
  grid-column: span 2;
}
.summary {
  grid-template-columns: minmax(0, 1fr) auto;
}
.summary h2 {
  @apply shrink-0;
}
.legend {
  @apply min-w-0;
}
.summary > div:first-child {
  @apply min-w-0 flex-wrap;
}
.summary button {
  @apply whitespace-nowrap;
}
.task-grid {
  @apply grid items-center gap-x-3 gap-y-2.5 border-t border-gray-100 px-4 dark:border-dark-700 sm:px-5;
  grid-template-columns: minmax(0, 1fr) minmax(0, 1fr);
}
.headings {
  display: none;
}
.task-list > li {
  grid-template-areas: "identity identity" "classification state" "cost actions" "time time" "owner owner";
}
.task-list .identity { grid-area: identity; }
.task-list .classification { grid-area: classification; }
.task-list .state { grid-area: state; }
.task-list .cost { grid-area: cost; }
.task-list .time { grid-area: time; }
.task-list .owner { grid-area: owner; }
.task-list .actions { grid-area: actions; }
.task-list .actions { @apply flex-nowrap; }
.task-list .state {
  @apply row-auto col-auto text-right;
}
.task-list .state > div { @apply ml-auto; }
.task-list .classification { @apply flex-col items-start; }
.secondary {
  @apply text-xs text-gray-500 dark:text-dark-300;
}
.classification, .time, .cost {
  @apply flex flex-wrap items-center gap-x-2 gap-y-1;
}
.classification, .time {
  @apply min-w-0 text-xs;
}
.classification > span {
  @apply min-w-0;
}
.classification > span:first-child {
  @apply shrink-0;
}
.owner {
  @apply col-span-2 flex gap-1 text-xs text-gray-500 dark:text-dark-300;
}
.identity, .time {
  @apply col-span-2;
}
.state {
  @apply col-start-2 row-start-2 text-right;
}
.state > div {
  @apply ml-auto;
}
.action {
  @apply inline-flex min-h-9 min-w-9 items-center justify-center gap-1 rounded-lg text-xs text-gray-600 hover:bg-gray-100 hover:text-primary-700 disabled:opacity-50 dark:text-dark-200 dark:hover:bg-dark-700 dark:hover:text-primary-300;
}
@container (min-width: 38rem) {
  .filters {
    grid-template-columns: repeat(3, minmax(0, 1fr));
  }
  .filters > :first-child, .filter-actions, .admin .task-search {
    grid-column: span 1;
  }
  .admin .filters {
    grid-template-columns: repeat(4, minmax(0, 1fr));
  }
  .admin .task-search {
    grid-column: span 2;
  }
  .summary {
    grid-template-columns: auto 1fr auto;
    @apply gap-x-6;
  }
  .legend {
    @apply col-span-1 flex-nowrap overflow-x-auto;
  }
  .summary button {
    grid-column: 3;
  }
}
@container (min-width: 51rem) {
  .headings {
    display: grid;
  }
  .task-grid {
    grid-template-columns: minmax(0, 2fr) minmax(0, .85fr) minmax(0, 1fr) minmax(0, .85fr) 7.5rem 9rem;
  }
  .admin .task-grid {
    grid-template-columns: minmax(0, 2fr) minmax(0, .85fr) minmax(0, 1.25fr) minmax(0, 1fr) minmax(0, .88fr) 7.5rem 9rem;
  }
  .identity, .owner, .state, .time {
    grid-area: auto;
  }
  .task-list > li { grid-template-areas: none; }
  .task-list .identity, .task-list .classification, .task-list .state, .task-list .cost, .task-list .time, .task-list .owner, .task-list .actions {
    grid-area: auto;
    grid-column: auto;
  }
  .task-list .state {
    @apply text-left;
  }
  .task-list .state > div {
    @apply ml-0;
  }
  .classification, .time, .owner, .cost {
    @apply min-w-0 flex-col items-start text-sm text-gray-800 dark:text-dark-100;
  }
  .classification .secondary {
    @apply max-w-full;
  }
  .classification > span:first-child {
    @apply shrink;
  }
  .owner span {
    @apply max-w-full;
  }
  .action {
    @apply min-h-8 min-w-8;
  }
}
@container (min-width: 60rem) {
  .filters {
    grid-template-columns: 1.15fr 1fr 1fr 1fr 1.8fr auto;
  }
}
@container (min-width: 68rem) {
  .admin .filters {
    grid-template-columns: 1.15fr 1fr 1fr 1.2fr 1fr 1.65fr auto;
  }
  .admin .task-search {
    grid-column: span 1;
  }
  .task-grid {
    @apply gap-x-5;
  }
}
@container (max-width: 37.99rem) {
  .summary > div:first-child {
    @apply col-span-2;
  }
  .summary .legend {
    @apply col-span-2 grid grid-cols-3 gap-x-2;
  }
  .summary button {
    grid-column: 2;
  }
  .legend {
    @apply grid grid-cols-3 gap-x-1;
  }
}
@media (prefers-reduced-motion: reduce) {
  .task-logs :deep(*) {
    transition: none;
  }
}
</style>
