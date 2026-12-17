import type { TaskLog } from '@/api/taskLogs'

type Translate = (key: string, params?: Record<string, unknown>) => string

export function taskDurationMs(row: TaskLog, now: number = Date.now()): number {
  const end = row.finished_at ? Date.parse(row.finished_at) : now
  return end - Date.parse(row.submitted_at)
}

export function formatTaskDuration(ms: number): string {
  const s = Math.max(0, Math.floor(ms / 1000))
  if (s < 60) return `${s}s`
  if (s < 3600) return `${Math.floor(s / 60)}m ${s % 60}s`
  return `${Math.floor(s / 3600)}h ${Math.floor((s % 3600) / 60)}m`
}

export function taskListSummary(row: TaskLog, t: Translate): string {
  if (row.type === 'video') {
    return [row.resolution, row.seconds == null ? undefined : `${row.seconds}s`].filter(Boolean).join(' · ')
  }

  if (row.item_count == null) return ''
  if (row.type === 'batch_image') {
    return t('taskLogs.batchItems', { total: row.item_count, success: row.success_count ?? 0 })
  }

  const parts = []
  if (row.request_mode) parts.push(t(`taskLogs.requestModes.${row.request_mode}`))
  parts.push(t('taskLogs.imageItems', { total: row.item_count, saved: row.success_count ?? 0 }))
  return parts.join(' · ')
}

export const isTaskActive = (row: TaskLog): boolean => row.status === 'queued' || row.status === 'running'

export const canSettle = (row: TaskLog, admin: boolean): boolean =>
  admin && row.type === 'video' && !!row.settlement_state

// Both roles retrieve results through authenticated content endpoints.
export const hasResultLink = (row: TaskLog): boolean => row.has_result

export const settlementLabelKey: Record<string, string> = {
  reserved: 'admin.usage.videoSettlementReserved',
  charged: 'admin.usage.videoSettlementCharged',
  refunded: 'admin.usage.videoSettlementRefunded',
  released: 'admin.usage.videoSettlementReleased'
}

export function supportsTaskDetail(row: TaskLog): row is TaskLog & { type: 'video' | 'image' } {
  return row.type === 'image' || (row.type === 'video' && !row.task_id.startsWith('task_canvas_'))
}

const usd = new Intl.NumberFormat('en-US', {
  style: 'currency', currency: 'USD', minimumFractionDigits: 4, maximumFractionDigits: 10
})

export function formatTaskUSD(value?: number) {
  return value == null ? undefined : usd.format(value)
}

export const billingModeTranslationKeys: Record<string, string> = {
  video: 'taskLogs.modes.video',
  video_reference: 'taskLogs.modes.videoReference',
  per_request: 'taskLogs.modes.perRequest',
  image: 'taskLogs.modes.image',
  token: 'taskLogs.modes.token'
}

// 批量图片的列表金额可能来自预估值。视频列表也不保证已完成结算。
export function taskCostLabel(row: TaskLog): string {
  if (row.settlement_state && settlementLabelKey[row.settlement_state]) return settlementLabelKey[row.settlement_state]
  if (row.cost_known !== true) return 'taskLogs.costUnknown'
  if (row.type === 'batch_image') {
    if (row.cost_estimated === false) return 'taskLogs.finalCost'
    return row.cost_estimated || isTaskActive(row) ? 'taskLogs.estimate' : 'taskLogs.listCost'
  }
  return isTaskActive(row) && row.type === 'video' ? 'taskLogs.pendingCost' : 'taskLogs.listCost'
}
