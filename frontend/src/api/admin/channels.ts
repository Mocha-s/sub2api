/**
 * Admin Channels API endpoints
 * Handles channel management for administrators
 */

import { apiClient } from '../client'
import type { BillingMode, ChannelStatus, BillingModelSource } from '@/constants/channel'

export type { BillingMode } from '@/constants/channel'

export interface PricingInterval {
  id?: number
  min_tokens: number
  max_tokens: number | null
  tier_label: string
  input_price: number | null
  output_price: number | null
  cache_write_price: number | null
  cache_write_1h_price?: number | null
  cache_read_price: number | null
  input_multiplier: number | null
  output_multiplier: number | null
  cache_write_multiplier: number | null
  cache_read_multiplier: number | null
  per_request_price: number | null
  video_price_per_second: number | null
  video_reference_price_per_second?: number | null
  sort_order: number
}

export interface ChannelTimePricingPeriod {
  start_time: string
  end_time: string
  multiplier: number
}

export interface ChannelTimePricing {
  timezone: string
  weekdays_only?: boolean
  periods: ChannelTimePricingPeriod[]
}

export interface ChannelModelPricing {
  id?: number
  platform: string
  models: string[]
  description: string
  billing_mode: BillingMode
  input_price: number | null
  output_price: number | null
  cache_write_price: number | null
  cache_write_1h_price?: number | null
  cache_read_price: number | null
  fast_multiplier?: number | null
  flex_multiplier?: number | null
  reasoning_effort_multipliers?: Record<string, number> | null
  image_input_price: number | null
  image_output_price: number | null
  per_request_price: number | null
  video_price_per_second: number | null
  video_reference_price_per_second?: number | null
  video_default_seconds: number | null
  video_extra_seconds?: number | null
  video_allowed_seconds: number[]
  audio_model_prices?: Record<string, number>
  intervals: PricingInterval[]
  time_pricing: ChannelTimePricing | null
}

export type AccountStatsModelPricing = Omit<ChannelModelPricing, 'description'>

export interface AccountStatsPricingRule {
  id?: number
  name: string
  group_ids: number[]
  account_ids: number[]
  pricing: AccountStatsModelPricing[]
}

export interface Channel {
  source_group_id?: number | null
  id: number
  name: string
  description: string
  status: ChannelStatus
  billing_model_source: BillingModelSource
  restrict_models: boolean
  features_config?: Record<string, unknown>
  group_ids: number[]
  model_pricing: ChannelModelPricing[]
  model_mapping: Record<string, Record<string, string>> // platform → {src→dst}
  apply_pricing_to_account_stats: boolean
  account_stats_pricing_rules: AccountStatsPricingRule[]
  created_at: string
  updated_at: string
}

export interface CreateChannelRequest {
  source_group_id?: number | null
  name: string
  description?: string
  group_ids?: number[]
  model_pricing?: ChannelModelPricing[]
  model_mapping?: Record<string, Record<string, string>>
  billing_model_source?: string
  restrict_models?: boolean
  features_config?: Record<string, unknown>
  apply_pricing_to_account_stats?: boolean
  account_stats_pricing_rules?: AccountStatsPricingRule[]
}

export interface UpdateChannelRequest {
  source_group_id?: number | null
  name?: string
  description?: string
  status?: string
  group_ids?: number[]
  model_pricing?: ChannelModelPricing[]
  model_mapping?: Record<string, Record<string, string>>
  billing_model_source?: string
  restrict_models?: boolean
  features_config?: Record<string, unknown>
  apply_pricing_to_account_stats?: boolean
  account_stats_pricing_rules?: AccountStatsPricingRule[]
}

interface PaginatedResponse<T> {
  items: T[]
  total: number
}

/**
 * List channels with pagination
 */
export async function list(
  page: number = 1,
  pageSize: number = 20,
  filters?: {
    status?: string
    search?: string
    sort_by?: string
    sort_order?: 'asc' | 'desc'
  },
  options?: { signal?: AbortSignal }
): Promise<PaginatedResponse<Channel>> {
  const { data } = await apiClient.get<PaginatedResponse<Channel>>('/admin/channels', {
    params: {
      page,
      page_size: pageSize,
      ...filters
    },
    signal: options?.signal
  })
  return data
}

/**
 * Get channel by ID
 */
export async function getById(id: number): Promise<Channel> {
  const { data } = await apiClient.get<Channel>(`/admin/channels/${id}`)
  return data
}

/**
 * Create a new channel
 */
export async function create(req: CreateChannelRequest): Promise<Channel> {
  const { data } = await apiClient.post<Channel>('/admin/channels', req)
  return data
}

/**
 * Update a channel
 */
export async function update(id: number, req: UpdateChannelRequest): Promise<Channel> {
  const { data } = await apiClient.put<Channel>(`/admin/channels/${id}`, req)
  return data
}

/**
 * Delete a channel
 */
export async function remove(id: number): Promise<void> {
  await apiClient.delete(`/admin/channels/${id}`)
}

export interface ModelDefaultPricing {
  found: boolean
  input_price?: number    // per-token price
  output_price?: number
  cache_write_price?: number
  cache_write_1h_price?: number | null
  cache_read_price?: number
  image_input_price?: number
  image_output_price?: number
  reasoning_effort_multipliers?: Record<string, number> | null
}

export async function getModelDefaultPricing(model: string): Promise<ModelDefaultPricing> {
  const { data } = await apiClient.get<ModelDefaultPricing>('/admin/channels/model-pricing', {
    params: { model }
  })
  return data
}

export interface SyncPricingModelsResult {
  models: string[]
}

export type GroupUpstreamModels = Record<number, Record<string, Record<string, string[]>>>

export async function getUpstreamModels(signal: AbortSignal): Promise<GroupUpstreamModels> {
  const { data } = await apiClient.get<GroupUpstreamModels>('/admin/channels/pricing/upstream-models', { signal })
  return data
}

/**
 * Fetch the latest model names from the LiteLLM pricing catalog for the given platform
 */
export async function syncPricingModels(platform: string): Promise<SyncPricingModelsResult> {
  const { data } = await apiClient.get<SyncPricingModelsResult>('/admin/channels/pricing/sync-models', {
    params: { platform }
  })
  return data
}

export type CanvasBillingMode = 'video' | 'per_request'
export interface CanvasSalesTier {
  tier_label: string
  price_usd: number
  reference_price_usd: number
}
export interface CanvasVideoFamily {
  family: string
  source_models?: string[] // 仅用于读取旧配置
  billing_mode?: CanvasBillingMode
  sales_pricing?: { tiers: CanvasSalesTier[] }
  balanced_min_success_rate: number
  economy_max_usd: number
}

export type ExclusiveMediaPreview = Array<{ model: string; billing_mode: string; unit_price: number }> | {
  strategies: Array<{
    id: string
    family: string
    mode: 'reliable' | 'balanced' | 'economy'
    candidates: Array<{ source_model: string; account_id: number; source_price_usd: number; sales_unit_price_usd: number; sales_order_price_usd: number; success_rate: number | null; request_resolution: string; baseline_preview: boolean }>
  }>
}

export async function previewExclusiveMedia(req: CreateChannelRequest & { preview_seconds?: number; preview_resolution?: string }) {
  const { data } = await apiClient.post<ExclusiveMediaPreview>('/admin/channels/pricing/exclusive-preview', req)
  return data
}

const channelsAPI = { previewExclusiveMedia, list, getById, create, update, remove, getModelDefaultPricing, syncPricingModels }
export default channelsAPI
