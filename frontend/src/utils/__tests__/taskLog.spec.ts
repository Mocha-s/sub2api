import { describe, expect, it } from 'vitest'
import type { TaskLog } from '@/api/taskLogs'
import {
  canSettle,
  formatTaskDuration,
  hasResultLink,
  isTaskActive,
  taskDurationMs,
  taskListSummary,
  billingModeTranslationKeys,
  taskCostLabel
} from '../taskLog'

const row = (over: Partial<TaskLog> = {}): TaskLog => ({
  type: 'video',
  task_id: 'task_1',
  platform: 'openai',
  model: 'sora-2',
  status: 'succeeded',
  raw_status: 'completed',
  progress: 100,
  submitted_at: '2026-11-13T00:00:00Z',
  finished_at: '2026-11-13T00:01:23Z',
  cost_usd: 0.8,
  prompt: 'p',
  has_result: true,
  ...over
})
const t = (key: string, params?: Record<string, unknown>) => `${key}:${JSON.stringify(params ?? {})}`

describe('taskLog utils', () => {
  it('花费时间：已结束用结束时间，未结束用当前时间', () => {
    expect(taskDurationMs(row())).toBe(83_000)
    const now = Date.parse('2026-11-13T00:00:45Z')
    expect(taskDurationMs(row({ finished_at: null }), now)).toBe(45_000)
  })

  it('格式化耗时', () => {
    expect(formatTaskDuration(45_000)).toBe('45s')
    expect(formatTaskDuration(83_000)).toBe('1m 23s')
    expect(formatTaskDuration(3_723_000)).toBe('1h 2m')
    expect(formatTaskDuration(-5)).toBe('0s')
  })

  it('列表摘要：视频带分辨率和生成时长，不虚构缺失值', () => {
    expect(taskListSummary(row({ resolution: '720p', seconds: 8 }), t)).toBe('720p · 8s')
    expect(taskListSummary(row({ seconds: 0 }), t)).toBe('0s')
    expect(taskListSummary(row(), t)).toBe('')
  })

  it('列表摘要：批量图片显示成功数和总数', () => {
    const batch = row({ type: 'batch_image', model: 'imagen', item_count: 20, success_count: 18, cost_usd: 1.5 })
    expect(taskListSummary(batch, t)).toBe('taskLogs.batchItems:{"total":20,"success":18}')
    expect(taskListSummary({ ...batch, success_count: undefined }, t)).toBe('taskLogs.batchItems:{"total":20,"success":0}')
    expect(taskListSummary({ ...batch, item_count: undefined }, t)).toBe('')
  })

  it('图片列表显示已知数量，不将费用放进摘要', () => {
    const image = row({ type: 'image', model: 'imagen', request_mode: 'async', item_count: 2, success_count: 2, cost_usd: 0, cost_known: false })
    expect(taskListSummary(image, t)).toBe('taskLogs.requestModes.async:{} · taskLogs.imageItems:{"total":2,"saved":2}')
    expect(taskListSummary({ ...image, cost_known: true }, t)).not.toContain('$0.0000')
  })

  it('把五种计费模式映射到双语翻译键', () => {
    expect(billingModeTranslationKeys).toEqual({
      video: 'taskLogs.modes.video',
      video_reference: 'taskLogs.modes.videoReference',
      per_request: 'taskLogs.modes.perRequest',
      image: 'taskLogs.modes.image',
      token: 'taskLogs.modes.token'
    })
  })

  it('解释列表费用状态，不将估算、待结算和未知显示成实际费用', () => {
    expect(taskCostLabel(row({ type: 'batch_image', status: 'running', cost_known: true }))).toBe('taskLogs.estimate')
    expect(taskCostLabel(row({ type: 'batch_image', status: 'running' }))).toBe('taskLogs.costUnknown')
    expect(taskCostLabel(row({ type: 'batch_image', status: 'succeeded', cost_known: true }))).toBe('taskLogs.listCost')
    expect(taskCostLabel(row({ status: 'running', settlement_state: 'reserved' }))).toBe('admin.usage.videoSettlementReserved')
    expect(taskCostLabel(row({ type: 'image', status: 'succeeded' }))).toBe('taskLogs.costUnknown')
    expect(taskCostLabel(row({ type: 'image', status: 'succeeded', cost_known: false }))).toBe('taskLogs.costUnknown')
    expect(taskCostLabel(row({ type: 'image', status: 'succeeded', cost_known: true, cost_usd: 0 }))).toBe('taskLogs.listCost')
  })

  it('只有排队中和进行中的任务触发自动刷新', () => {
    expect(isTaskActive(row({ status: 'queued' }))).toBe(true)
    expect(isTaskActive(row({ status: 'running' }))).toBe(true)
    for (const status of ['succeeded', 'failed', 'cancelled', 'expired'] as const) {
      expect(isTaskActive(row({ status }))).toBe(false)
    }
  })

  it('结算入口只在管理端、有结算记录的视频行出现', () => {
    expect(canSettle(row({ settlement_state: 'charged' }), true)).toBe(true)
    expect(canSettle(row({ settlement_state: 'charged' }), false)).toBe(false)
    expect(canSettle(row(), true)).toBe(false)
    expect(canSettle(row({ type: 'batch_image', settlement_state: 'charged' }), true)).toBe(false)
  })

  it('结果入口使用内容代理，不依赖上游地址', () => {
    expect(hasResultLink(row())).toBe(true)
    expect(hasResultLink(row({ has_result: false }))).toBe(false)
    expect(hasResultLink(row({ type: 'batch_image' }))).toBe(true)
    expect(hasResultLink(row({ type: 'image' }))).toBe(true)
  })
})
