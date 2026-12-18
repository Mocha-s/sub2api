/**
 * 任务日志API，用户端与管理端共用。
 */

import { apiClient } from './client'
import type { PaginatedResponse } from '@/types'
import type { AxiosProgressEvent } from 'axios'

export type TaskLogType = 'video' | 'batch_image' | 'image'
export type TaskLogStatus = 'queued' | 'running' | 'succeeded' | 'failed' | 'cancelled' | 'expired'

export interface TaskLog {
  type: TaskLogType
  task_id: string
  platform: string
  model: string
  status: TaskLogStatus
  raw_status: string
  progress: number
  submitted_at: string
  finished_at: string | null
  resolution?: string
  seconds?: number
  item_count?: number
  success_count?: number
  fail_count?: number
  cost_usd: number
  cost_known?: boolean
  cost_estimated?: boolean
  prompt: string
  error_code?: string
  error_message?: string
  has_result: boolean
  request_mode?: 'sync' | 'async'
  // 以下仅管理端返回
  result_url?: string
  settlement_state?: string
  actual_cost_usd?: number
  refunded_cost_usd?: number
  user_id?: number
  user_email?: string
}

export interface TaskLogDetail {
  task_id: string
  request: {
    aspect_ratio?: string
    resolution?: string
    seconds?: number
    image_count?: number
    video_count?: number
    audio_count?: number
  }
  billing: {
    billing_mode?: string
    billing_model?: string
    billing_source?: 'balance' | 'subscription' | 'team'
    unit_price_usd?: number
    generated_unit_price_usd?: number
    gross_cost_usd?: number
    rate_multiplier?: number
    billing_seconds?: number
    reference_video_seconds?: number
    initial_cost_usd?: number
    final_cost_usd?: number
  }
}

export interface VideoTaskDiagnostics {
  task_id: string
  status: string
  provider_status: string
  error_message: string
  request_body: Record<string, unknown> | null
  request_body_truncated: boolean
  upstream_response_body: Record<string, unknown> | null
  upstream_response_body_truncated: boolean
  upstream_status_code?: number
}

export interface ImageTaskDiagnostics {
  task_id: string
  request_body: Record<string, unknown> | null
  request_body_truncated: boolean
  upstream_status_code?: number
  upstream_response_body: Record<string, unknown> | null
  upstream_response_body_truncated: boolean
}

export interface TaskLogQuery {
  page?: number
  page_size?: number
  type?: string
  status?: string
  platform?: string
  task_id?: string
  start?: string
  end?: string
  user_id?: number
}

const base = (admin: boolean) => (admin ? '/admin/task-logs' : '/task-logs')

export async function listTaskLogs(admin: boolean, params: TaskLogQuery, signal?: AbortSignal): Promise<PaginatedResponse<TaskLog>> {
  const { data } = await apiClient.get(base(admin), { params, signal })
  return data
}

export async function fetchTaskLogDetail(
  admin: boolean, type: 'video' | 'image', taskId: string, signal: AbortSignal
): Promise<TaskLogDetail> {
  const { data } = await apiClient.get<TaskLogDetail>(
    `${base(admin)}/${type}/${encodeURIComponent(taskId)}/detail`, { signal }
  )
  return data
}

export async function fetchVideoTaskDiagnostics(taskId: string, signal?: AbortSignal): Promise<VideoTaskDiagnostics> {
  const { data } = await apiClient.get<VideoTaskDiagnostics>(
    `/admin/task-logs/video/${encodeURIComponent(taskId)}/diagnostics`,
    { signal }
  )
  return data
}

export async function fetchImageTaskDiagnostics(taskId: string, signal?: AbortSignal): Promise<ImageTaskDiagnostics> {
  const { data } = await apiClient.get<ImageTaskDiagnostics>(
    `/admin/task-logs/image/${encodeURIComponent(taskId)}/diagnostics`,
    { signal }
  )
  return data
}

// 视频和压缩包可能很大，不套用默认的 30 秒超时。
export async function fetchVideoContent(admin: boolean, taskId: string, signal?: AbortSignal, onDownloadProgress?: (event: AxiosProgressEvent) => void): Promise<Blob> {
  const request = async () => {
    const { data, status, headers } = await apiClient.get<Blob>(`${base(admin)}/video/${encodeURIComponent(taskId)}/content`, {
      responseType: 'blob',
      timeout: 0,
      signal,
      onDownloadProgress
    })
    // 浏览器会自动解压，只有未压缩时才能用 Content-Length 校验 Blob 大小。
    const length = headers?.['content-length']
    const encoding = headers?.['content-encoding']
    const sizeMismatch = length != null && (!encoding || encoding === 'identity') && data?.size !== Number(length)
    if (status === 206 || headers?.['content-range'] || !data?.size || sizeMismatch) {
      return Promise.reject({ status: 0, code: 'ERR_BAD_RESPONSE' })
    }
    return data
  }

  try {
    return await request()
  } catch (error) {
    const { status, code } = (error ?? {}) as { status?: number; code?: string }
    const retryable = status && status > 0
      ? [502, 503, 504].includes(status)
      : ['ERR_NETWORK', 'ECONNABORTED', 'ETIMEDOUT', 'ERR_BAD_RESPONSE'].includes(code ?? '')
    if (signal?.aborted || !retryable) throw error
    signal?.throwIfAborted()
    await new Promise<void>((resolve, reject) => {
      const timeout = setTimeout(() => {
        signal?.removeEventListener('abort', abort)
        resolve()
      }, 500)
      const abort = () => {
        clearTimeout(timeout)
        reject(signal?.reason)
      }
      signal?.addEventListener('abort', abort, { once: true })
    })
    signal?.throwIfAborted()
    onDownloadProgress?.({ loaded: 0, bytes: 0, lengthComputable: false, download: true })
    return request()
  }
}

export async function fetchImageContent(admin: boolean, taskId: string, index: number, signal?: AbortSignal, onDownloadProgress?: (event: AxiosProgressEvent) => void): Promise<Blob> {
  const { data } = await apiClient.get(`${base(admin)}/image/${encodeURIComponent(taskId)}/content`, {
    params: { index },
    responseType: 'blob',
    timeout: 0,
    signal,
    onDownloadProgress
  })
  return data
}

export async function downloadBatchImages(admin: boolean, batchId: string, signal?: AbortSignal): Promise<Blob> {
  const { data } = await apiClient.get(`${base(admin)}/batch-image/${encodeURIComponent(batchId)}/download`, {
    responseType: 'blob',
    timeout: 0,
    signal
  })
  return data
}
