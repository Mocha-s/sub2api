import { DOMWrapper, enableAutoUnmount, flushPromises, mount } from '@vue/test-utils'
import { createPinia } from 'pinia'
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { createI18n } from 'vue-i18n'

import type { Channel, UpdateChannelRequest } from '@/api/admin/channels'
import PricingEntryCard from '@/components/admin/channel/PricingEntryCard.vue'
import zh from '@/i18n/locales/zh'
import ChannelsView from '../ChannelsView.vue'

const { getAllGroups, listChannels, updateChannel, previewExclusiveMedia, showError } = vi.hoisted(() => {
  vi.stubGlobal('__INTLIFY_JIT_COMPILATION__', true)
  return {
    getAllGroups: vi.fn(),
    listChannels: vi.fn(),
    updateChannel: vi.fn<(id: number, req: UpdateChannelRequest) => Promise<Channel>>(),
    previewExclusiveMedia: vi.fn(),
    showError: vi.fn(),
  }
})

vi.mock('@/api/admin', () => ({
  adminAPI: {
    channels: { list: listChannels, update: updateChannel, previewExclusiveMedia },
    groups: { getAll: getAllGroups },
    settings: { getWebSearchEmulationConfig: vi.fn().mockResolvedValue({ enabled: false }) },
  },
}))

vi.mock('@/stores/app', () => ({
  useAppStore: () => ({ showError, showSuccess: vi.fn() }),
}))

const tiers = [
  { tier_label: '480p', price_usd: 0, reference_price_usd: 1.25 },
  { tier_label: '720p', price_usd: 2.5, reference_price_usd: 0 },
  { tier_label: '1080p', price_usd: 3.75, reference_price_usd: 4.5 },
]
const family = {
  family: 'seedance-2.5',
  balanced_min_success_rate: 95,
  economy_max_usd: 12,
  billing_mode: 'per_request',
  sales_pricing: { tiers },
}
const legacyModel = 'seedance-2.5-legacy'
const sourceModel = 'seedance-2.5-720p'

function exclusiveChannel(): Channel {
  return {
    id: 7,
    name: 'Exclusive video',
    description: '',
    status: 'active',
    billing_model_source: 'channel_mapped',
    restrict_models: false,
    group_ids: [3],
    source_group_id: 4,
    model_pricing: [{
      platform: 'openai',
      models: [legacyModel],
      description: '',
      billing_mode: 'video',
      input_price: null,
      output_price: null,
      cache_write_price: null,
      cache_read_price: null,
      image_input_price: null,
      image_output_price: null,
      per_request_price: null,
      video_price_per_second: 0.1,
      video_default_seconds: null,
      video_allowed_seconds: [],
      intervals: [],
      time_pricing: null,
    }],
    model_mapping: {},
    apply_pricing_to_account_stats: false,
    account_stats_pricing_rules: [],
    created_at: '2026-11-30T00:00:00Z',
    updated_at: '2026-11-30T00:00:00Z',
  }
}

function canvasChannel(): Channel {
  return {
    ...exclusiveChannel(),
    model_pricing: [],
    features_config: { canvas_video: { families: [family] } },
  }
}

const host = document.createElement('div')
enableAutoUnmount(afterEach)
afterEach(() => host.remove())

async function mountEditor(initial: Channel) {
  let stored = initial
  listChannels.mockImplementation(async () => ({ items: [stored], total: 1 }))
  updateChannel.mockImplementation(async (_id, req) => {
    // Reopen from list data persisted from the actual write, not from an expected-price fixture.
    stored = { ...stored, ...JSON.parse(JSON.stringify(req)) }
    return stored
  })
  document.body.append(host)
  const page = mount(ChannelsView, {
    attachTo: host,
    global: {
      plugins: [createPinia(), createI18n({ legacy: false, locale: 'zh', messages: { zh }, missingWarn: false })],
      stubs: { AppLayout: { template: '<main><slot /></main>' }, teleport: true },
    },
  })
  const open = async () => {
    const edit = page.findAll('button').find(node => node.text() === '编辑' && node.isVisible())
    expect(edit, 'channel list must show an Edit action').toBeDefined()
    await edit?.trigger('click')
    await flushPromises()
    return page.get('[role="dialog"]')
  }
  await flushPromises()
  return { page, open, dialog: await open() }
}

type Dialog = Awaited<ReturnType<typeof mountEditor>>['dialog']
type PriceColumn = 'price_usd' | 'reference_price_usd'
const priceColumns = ['price_usd', 'reference_price_usd'] as const

async function clickButton(dialog: Dialog, text: string | RegExp) {
  const button = dialog.findAll('button').find(node => node.isVisible() && (
    typeof text === 'string' ? node.text() === text : text.test(node.text())
  ))
  expect(button, `visible button ${text}`).toBeDefined()
  await button?.trigger('click')
  await flushPromises()
}

function labeledInput(dialog: Dialog, text: string) {
  const label = dialog.findAll('label').find(node => node.text().startsWith(text) && node.find('input').exists())
  expect(label, `label for ${text}`).toBeDefined()
  return label!.get('input')
}

function priceControl(dialog: Dialog, tier: string, column: PriceColumn) {
  const kind = column === 'price_usd' ? 'standard' : 'reference'
  const input = dialog.find<HTMLInputElement>(`input[data-canvas-price="${tier}:${kind}"]`)
  expect(input.exists() && input.isVisible() && !input.element.disabled && !input.element.readOnly,
    `Canvas must render an editable ${tier} ${column} cell`).toBe(true)
  return input
}

function showsFree(input: HTMLInputElement) {
  for (let cell = input.parentElement; cell?.querySelectorAll('input[data-canvas-price]').length === 1; cell = cell.parentElement) {
    if (cell.textContent?.includes('免费')) return true
  }
  return false
}

async function submit(dialog: Dialog) {
  dialog.get<HTMLButtonElement>('button[type="submit"][form="channel-form"]').element.click()
  await flushPromises()
}

describe('ChannelsView Canvas strategy pricing', () => {
  beforeEach(() => {
    vi.clearAllMocks()
    getAllGroups.mockResolvedValue([
      { id: 3, name: 'Sales group', platform: 'openai', is_exclusive: true, status: 'active', rate_multiplier: 1 },
      { id: 4, name: 'Source group', platform: 'openai', is_exclusive: false, status: 'active', rate_multiplier: 1 },
    ])
  })

  it('saves all six Canvas prices without manual source models and reopens numeric zero as free', async () => {
    const { page, open, dialog } = await mountEditor(exclusiveChannel())
    await labeledInput(dialog, '只销售视频策略模型').setValue(true)
    await clickButton(dialog, '添加模型系列')
    await labeledInput(dialog, '模型系列 ID').setValue(family.family)
    await labeledInput(dialog, '性价比').setValue(family.balanced_min_success_rate)
    await labeledInput(dialog, '经济').setValue(family.economy_max_usd)

    for (const tier of tiers) {
      for (const column of priceColumns) {
        await priceControl(dialog, tier.tier_label, column).setValue(String(tier[column]))
      }
    }
    const mode = dialog.get<HTMLSelectElement>('select[data-canvas-billing-mode]')
    await mode.setValue('video')
    expect(dialog.get('#channel-form').text()).toMatch(/USD\s*\/\s*秒/)
    await mode.setValue('per_request')
    expect(dialog.get('#channel-form').text()).toMatch(/USD\s*\/\s*次/)
    await submit(dialog)

    expect(showError).not.toHaveBeenCalled()
    expect(updateChannel).toHaveBeenCalledTimes(1)
    const [id, request] = updateChannel.mock.calls[0]
    expect(id).toBe(7)
    expect(request).toMatchObject({ source_group_id: 4, group_ids: [3] })
    expect(request.model_pricing ?? []).toEqual([])
    const config = request.features_config?.canvas_video as { families: Array<typeof family & { source_models?: string[] }> }
    expect(config?.families).toHaveLength(1)
    expect(config.families[0]).toMatchObject({
      ...family,
      sales_pricing: { tiers: expect.arrayContaining(tiers) },
    })
    expect(config.families[0].sales_pricing.tiers).toHaveLength(3)
    expect(config.families[0].source_models ?? []).toEqual([])
    expect(page.find('#channel-form').exists()).toBe(false)

    const reopened = await open()
    expect(reopened.get<HTMLSelectElement>('select[data-canvas-billing-mode]').element.value).toBe('per_request')
    for (const tier of tiers) {
      for (const column of priceColumns) {
        const { element } = priceControl(reopened, tier.tier_label, column)
        expect(element.value).toBe(String(tier[column]))
        expect(showsFree(element), `${tier.tier_label} ${column} must only say 免费 for numeric zero`).toBe(tier[column] === 0)
      }
    }
  })

  it('blocks clearing a required price in either column, but accepts restoring explicit zero', async () => {
    const { dialog } = await mountEditor(canvasChannel())
    for (const [tier, column] of [['480p', 'price_usd'], ['720p', 'reference_price_usd']] as const) {
      const input = priceControl(dialog, tier, column)
      expect(input.element.value).toBe('0')
      await input.setValue('')
      expect(input.element.value).toBe('')
      await submit(dialog)
      expect(updateChannel, `missing ${tier} ${column} must not reach the save API`).not.toHaveBeenCalled()
      await input.setValue('0')
    }
    await submit(dialog)
    expect(updateChannel).toHaveBeenCalledTimes(1)
  })

  it('hides the old sales card and its manual source model field when Canvas is enabled', async () => {
    const channel = {
      ...exclusiveChannel(),
      features_config: { canvas_video: { families: [{ ...family, source_models: [sourceModel] }] } },
    }
    const { page, dialog } = await mountEditor(channel)
    expect(labeledInput(dialog, '只销售视频策略模型').element.checked).toBe(true)
    const manualSource = dialog.findAll('label').find(node => node.text().includes('来源模型 ID') && node.find('textarea').exists())
    expect.soft(manualSource?.isVisible() ?? false, 'Canvas must not show the manual source models textarea').toBe(false)

    await clickButton(dialog, 'OpenAI')
    expect(dialog.get('.channel-tab-active').text()).toBe('OpenAI')
    const oldCard = page.findComponent(PricingEntryCard)
    expect(oldCard.exists() && oldCard.isVisible(), 'Canvas must hide the old sales price card').toBe(false)
  })

  it('labels rendered candidates as a baseline preview rather than a user bill', async () => {
    const channel = canvasChannel()
    channel.features_config = { canvas_video: { families: [{ ...family, source_models: [sourceModel] }] } }
    previewExclusiveMedia.mockResolvedValue({
      strategies: [{
        id: 'seedance-2.5-balanced',
        family: family.family,
        mode: 'balanced',
        candidates: [{ source_model: sourceModel, account_id: 42, price_usd: 6.5, success_rate: 98 }],
      }],
    })
    const { dialog } = await mountEditor(channel)
    await clickButton(dialog, /预览(候选|线路)|基准预览/)

    expect(previewExclusiveMedia).toHaveBeenCalledWith(expect.objectContaining({ source_group_id: 4 }))
    expect(dialog.text()).toContain('seedance-2.5-balanced')
    expect(dialog.text()).toContain(sourceModel)
    expect(dialog.findAll('*').some(node => node.isVisible() && node.text() === '基准预览')).toBe(true)
    expect(updateChannel).not.toHaveBeenCalled()
  })

  it('keeps and saves the legacy sales price card for non-Canvas exclusive channels (positive control)', async () => {
    const { page, dialog } = await mountEditor(exclusiveChannel())
    await clickButton(dialog, 'OpenAI')
    const oldCard = page.getComponent(PricingEntryCard)
    expect(oldCard.isVisible()).toBe(true)
    expect(oldCard.text()).toContain(legacyModel)
    await oldCard.findAll('div').find(node => node.text().startsWith(legacyModel))?.trigger('click')
    await oldCard.get<HTMLInputElement>('input[id$="-video-default-price"]').setValue('0.15')
    await submit(dialog)
    expect(showError).not.toHaveBeenCalled()
    expect(updateChannel).toHaveBeenCalledWith(7, expect.objectContaining({
      source_group_id: 4,
      model_pricing: [expect.objectContaining({ models: [legacyModel], video_price_per_second: 0.15 })],
    }))
  })
})
