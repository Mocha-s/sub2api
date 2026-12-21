import { describe, expect, it, vi } from 'vitest'
import { mount } from '@vue/test-utils'
import PlazaModelPricingTable from '../PlazaModelPricingTable.vue'
import type { PlazaModel } from '@/api/modelPlaza'

const language = vi.hoisted(() => {
  vi.stubGlobal('__INTLIFY_JIT_COMPILATION__', true) // Same runtime compiler as vite.config.ts.
  return { value: 'en' as 'en' | 'zh' }
})
vi.mock('vue-i18n', async () => {
  const actual = await vi.importActual<typeof import('vue-i18n')>('vue-i18n')
  const { default: en } = await import('@/i18n/locales/en/dashboard')
  const { default: zh } = await import('@/i18n/locales/zh/dashboard')
  const { t } = actual.createI18n({ legacy: false, messages: { en, zh } }).global
  return {
    ...actual,
    useI18n: () => ({
      locale: language,
      t: (key: string, params?: Record<string, unknown>) => {
        if (key.startsWith('modelPlaza.status.') || key.startsWith('modelPlaza.badges.') || key === 'modelPlaza.table.routeStatus') {
          return t(key, params ?? {}, { locale: language.value })
        }
        return params?.seconds != null ? `${key}:${params.seconds}` : key
      }
    })
  }
})

function tokenModel(overrides: Partial<PlazaModel> = {}): PlazaModel {
  return {
    name: 'claude-sonnet',
    platform: 'anthropic',
    pricing: {
      billing_mode: 'token',
      input_price: 3e-6,
      output_price: 1.5e-5,
      cache_write_price: 3.75e-6,
      cache_read_price: 3e-7,
      image_input_price: null,
      image_output_price: null,
      per_request_price: null,
      intervals: []
    },
    official_pricing: {
      input_price: 3e-6,
      output_price: 1.5e-5,
      cache_write_price: 3.75e-6,
      cache_write_1h_price: 6e-6,
      cache_read_price: 3e-7
    },
    ...overrides
  }
}

function mountTable(
  models: PlazaModel[],
  rateMultiplier: number,
  userRateMultiplier?: number | null,
  extraProps?: {
    imageRateIndependent?: boolean
    imageRateMultiplier?: number | null
    videoRateIndependent?: boolean
    videoRateMultiplier?: number | null
    peakWindow?: string
    peakRateMultiplier?: number | null
  }
) {
  return mount(PlazaModelPricingTable, {
    props: { models, rateMultiplier, userRateMultiplier: userRateMultiplier ?? null, ...extraProps }
  })
}

describe('PlazaModelPricingTable', () => {
  it('discloses extra seconds only for no-reference pricing in reference mode', async () => {
    const model = tokenModel({ name: 'reference-video', official_pricing: null })
    model.pricing!.billing_mode = 'video_reference'
    model.pricing!.video_price_per_second = 0.2
    model.pricing!.video_reference_price_per_second = 0.34
    model.pricing!.video_extra_seconds = 2
    const wrapper = mountTable([model], 1)
    expect(wrapper.text()).toContain('admin.channels.form.videoExtraSecondsNotice:2')
    expect(wrapper.text()).toContain('$0.20')
    expect(wrapper.text()).toContain('$0.34')
    model.pricing!.billing_mode = 'video'
    await wrapper.setProps({ models: [{ ...model }] })
    expect(wrapper.text()).not.toContain('videoExtraSecondsNotice')
    wrapper.unmount()
  })
  it('shows independent reference video prices using the video multiplier', () => {
    const model = tokenModel({ name: 'reference-video', official_pricing: null })
    model.pricing!.billing_mode = 'video_reference'
    model.pricing!.video_price_per_second = 0.2
    model.pricing!.video_reference_price_per_second = 0.34
    const wrapper = mountTable([model], 0.1, null, { videoRateIndependent: true, videoRateMultiplier: 1 })
    expect(wrapper.text()).toContain('$0.20')
    expect(wrapper.text()).toContain('$0.34')
    expect(wrapper.text()).toContain('admin.channels.form.videoReferencePricePerSecond')
    wrapper.unmount()
  })
  it.each([
    { enabled: true, multiplier: 1, userRate: 0.05, expected: 1 },
    { enabled: true, multiplier: 0.5, userRate: null, expected: 0.5 },
    { enabled: true, multiplier: 0, userRate: 0.05, expected: 0 },
    { enabled: true, multiplier: -1, userRate: null, expected: 0 },
    { enabled: false, multiplier: 1, userRate: 0.05, expected: 0.05 },
    { enabled: false, multiplier: 1, userRate: null, expected: 0.15 }
  ])('uses the video billing multiplier $expected when independent=$enabled', (tc) => {
    const model = tokenModel({ name: 'video-test', official_pricing: null })
    model.pricing!.billing_mode = 'video'
    model.pricing!.per_request_price = 2
    const wrapper = mountTable([model], 0.15, tc.userRate, {
      imageRateIndependent: true,
      imageRateMultiplier: 9,
      videoRateIndependent: tc.enabled,
      videoRateMultiplier: tc.multiplier
    })
    try {
      expect(wrapper.text()).toContain(`$${(2 * tc.expected).toFixed(2)}`)
      const rateCell = wrapper.findAll('tbody tr td').at(-1)!
      if (tc.enabled) expect(rateCell.text()).toBe(`${tc.expected}x`)
      else expect(rateCell.text()).toContain(`${tc.expected}x`)
    } finally {
      wrapper.unmount()
    }
  })

  it('applies video independent rates to resolution tiers', () => {
    const model = tokenModel({ name: 'video-tier-test', official_pricing: null })
    model.pricing!.billing_mode = 'video'
    model.pricing!.intervals = [{
      min_tokens: 0, max_tokens: null, tier_label: '720p',
      input_price: null, output_price: null, cache_write_price: null,
      cache_read_price: null, per_request_price: 2
    }]
    const wrapper = mountTable([model], 0.15, 0.05, {
      videoRateIndependent: true, videoRateMultiplier: 0.5
    })
    expect(wrapper.text()).toContain('720p')
    expect(wrapper.text()).toContain('$1.00')
    wrapper.unmount()
  })

  it('视频计费按每秒单价展示:分档芯片、单位后缀与默认价回退', () => {
    const model = tokenModel({
      name: 'video-canonical',
      pricing: {
        billing_mode: 'video',
        input_price: null,
        output_price: null,
        cache_write_price: null,
        cache_read_price: null,
        image_input_price: null,
        image_output_price: null,
        per_request_price: null,
        video_price_per_second: 0.06,
        video_default_seconds: 10,
        video_allowed_seconds: [5, 10],
        intervals: [
          {
            min_tokens: 0,
            max_tokens: null,
            tier_label: '480p',
            input_price: null,
            output_price: null,
            cache_write_price: null,
            cache_read_price: null,
            per_request_price: null,
            video_price_per_second: 0.05
          },
          {
            min_tokens: 0,
            max_tokens: null,
            tier_label: '720p',
            input_price: null,
            output_price: null,
            cache_write_price: null,
            cache_read_price: null,
            per_request_price: null,
            video_price_per_second: 0.09
          }
        ]
      },
      official_pricing: null
    })
    const wrapper = mountTable([model], 0.5)
    const text = wrapper.text()
    // 徽章与单位后缀标注按秒计费
    expect(text).toContain('modelPlaza.table.perSecond')
    expect(text).toContain('modelPlaza.table.perUnitSecond')
    // 分档芯片:480p $0.025 / 720p $0.045(倍率 0.5)
    expect(text).toContain('480p')
    expect(text).toContain('$0.025')
    expect(text).toContain('720p')
    expect(text).toContain('$0.045')
    wrapper.unmount()

    // 无分档时用默认每秒价(0.06 × 0.5)
    model.pricing!.intervals = []
    const flat = mountTable([model], 0.5)
    expect(flat.text()).toContain('$0.03')
    expect(flat.text()).toContain('modelPlaza.table.perUnitSecond')
    flat.unmount()
  })

  it('倍率为 1 时展示渠道单价原值($/1M),价格保底 2 位小数', () => {
    const wrapper = mountTable([tokenModel()], 1)
    const text = wrapper.text()
    expect(text).toContain('$3.00')
    expect(text).toContain('$15.00')
    // 缓存写 / 读(超过 2 位小数原样保留)
    expect(text).toContain('$3.75')
    expect(text).toContain('$0.30')
    // 倍率列
    expect(text).toContain('1x')
  })

  it('shows all configured reasoning multipliers in level order', () => {
    const model = tokenModel()
    model.pricing!.reasoning_effort_multipliers = { max: 3, none: 0.5, high: 1.5 }
    const wrapper = mountTable([model], 1)

    const badges = wrapper.findAll('[data-reasoning-effort]')
    expect(badges.map(badge => badge.attributes('data-reasoning-effort'))).toEqual(['none', 'high', 'max'])
    expect(badges.every(badge => badge.attributes('title') === 'modelPlaza.table.reasoningMultiplierHint')).toBe(true)
    expect(wrapper.text()).toContain('modelPlaza.table.reasoningMultiplierBadge')
  })

  it('does not show automatic reasoning charges for an unconfigured Fable model', () => {
    const wrapper = mountTable([tokenModel({ name: 'claude-fable-5-1' })], 1)
    expect(wrapper.find('[data-reasoning-effort]').exists()).toBe(false)
  })

  it('omits invalid or unsupported multipliers from display', () => {
    const model = tokenModel()
    model.pricing!.reasoning_effort_multipliers = { max: 0, high: Infinity, unknown: 2, low: 1 }
    const wrapper = mountTable([model], 1)
    expect(wrapper.findAll('[data-reasoning-effort]').map(badge => badge.attributes('data-reasoning-effort'))).toEqual(['low'])
  })

  it('倍率 ≠ 1 时价格列为折后实付价,官方价列保持原价', () => {
    const wrapper = mountTable([tokenModel()], 0.5)
    const text = wrapper.text()
    // 实付 = 3 × 0.5 / 15 × 0.5
    expect(text).toContain('$1.50')
    expect(text).toContain('$7.50')
    // 官方价原值仍在(官方列不乘倍率)
    expect(text).toContain('$3.00')
    expect(text).toContain('$15.00')
    expect(text).toContain('0.5x')
  })

  it('用户专属倍率覆盖分组倍率,并划线展示原倍率', () => {
    const wrapper = mountTable([tokenModel()], 1, 0.8)
    const text = wrapper.text()
    // 实付按 0.8:3 × 0.8 = 2.4
    expect(text).toContain('$2.40')
    expect(text).toContain('$12.00')
    // 倍率列:原倍率划线 + 专属倍率
    const struck = wrapper.find('td .line-through')
    expect(struck.exists()).toBe(true)
    expect(struck.text()).toBe('1x')
    expect(text).toContain('0.8x')
  })

  it.each([
    ['en', 'Recommended', 'Best value'],
    ['zh', '推荐', '性价比']
  ] as const)('shows the supplied badges alongside the model name in %s', (lang, recommended, bestValue) => {
    language.value = lang
    try {
      const wrapper = mountTable([
        tokenModel({ name: 'both', recommended: true, best_value: true }),
        tokenModel({ name: 'one', recommended: true, best_value: false }),
        tokenModel({ name: 'neither' })
      ], 1)
      const names = wrapper.findAll('tbody td:first-child').map(cell => cell.text())
      expect(names).toEqual([`both${recommended}${bestValue}`, `one${recommended}`, 'neither'])
    } finally {
      language.value = 'en'
    }
  })

  it('keeps discounted and official token subcolumns on opposite sides of description', () => {
    const wrapper = mountTable([tokenModel({ description: 'Token description' })], 0.5)
    const headers = wrapper.get('thead tr').findAll('th')
    expect(headers.map(th => th.text())).toEqual([
      'modelPlaza.table.model', 'Route status', expect.stringContaining('modelPlaza.table.paidPrice'),
      'modelPlaza.table.description', expect.stringContaining('modelPlaza.table.officialPrice'), 'modelPlaza.table.rate'
    ])
    expect(headers.map(th => [th.element.colSpan, th.element.rowSpan])).toEqual([
      [1, 2], [1, 2], [3, 1], [1, 2], [3, 1], [1, 2]
    ])
    const subcolumns = ['modelPlaza.table.input', 'modelPlaza.table.output', 'modelPlaza.table.cache']
    expect(wrapper.findAll('thead tr:nth-child(2) th').map(th => th.text())).toEqual([...subcolumns, ...subcolumns])
    expect(wrapper.findAll('tbody td').map(td => td.text())).toEqual([
      'claude-sonnet', 'common.noData', '$1.50', '$7.50', expect.stringContaining('$1.875'),
      'Token description', '$3.00', '$15.00', expect.stringContaining('$3.75'), '0.5x'
    ])
  })

  it('官方价包含 1h 缓存写入价;official_pricing 为 null 时官方三列显示 -', () => {
    const withOfficial = mountTable([tokenModel()], 1)
    expect(withOfficial.text()).toContain('$6.00')
    expect(withOfficial.text()).toContain('(1h')

    const withoutOfficial = mountTable([tokenModel({ official_pricing: null })], 1)
    const cells = withoutOfficial.findAll('tbody td')
    // 官方 输入/输出/缓存 三列均为 -
    expect(cells[6].text().trim()).toBe('-')
    expect(cells[7].text().trim()).toBe('-')
    expect(cells[8].text().trim()).toBe('-')
  })

  it('实付价分别展示自定义 5m 与 1h 缓存写入价', () => {
    const model = tokenModel()
    model.pricing!.cache_write_1h_price = 7e-6

    const wrapper = mountTable([model], 1)
    expect(wrapper.text()).toContain('$3.75')
    expect(wrapper.text()).toContain('$7.00')
    expect(wrapper.text()).toContain('(1h')
  })

  it('per_request 模型按单次价 × 倍率展示，纯按次表不显示官方价', () => {
    const model = tokenModel({
      name: 'search-tool',
      pricing: {
        billing_mode: 'per_request',
        input_price: null,
        output_price: null,
        cache_write_price: null,
        cache_read_price: null,
        image_input_price: null,
        image_output_price: null,
        per_request_price: 0.04,
        intervals: []
      },
      official_pricing: null
    })
    const wrapper = mountTable([model], 0.5)
    const text = wrapper.text()
    // 0.04 × 0.5 = 0.02,scale=1
    expect(text).toContain('$0.02')
    expect(text).toContain('modelPlaza.table.perRequest')
    // 单位后缀跟在价格后(按次 → / 次)
    expect(text).toContain('modelPlaza.table.perUnitRequest')
    expect(text).not.toContain('modelPlaza.table.officialPrice')
    const paid = wrapper.get('tbody tr').findAll('td')[2]
    expect(paid.text()).toContain('$0.02')
    expect(paid.element.colSpan).toBe(1)
  })

  it('token 模型阶梯定价内联进输入/输出列,按倍率折算', () => {
    const model = tokenModel({
      pricing: {
        billing_mode: 'token',
        input_price: 3e-6,
        output_price: 1.5e-5,
        cache_write_price: null,
        cache_read_price: null,
        image_input_price: null,
        image_output_price: null,
        per_request_price: null,
        intervals: [
          {
            min_tokens: 0,
            max_tokens: 200000,
            tier_label: '',
            input_price: 3e-6,
            output_price: 1.5e-5,
            cache_write_price: null,
            cache_read_price: null,
            per_request_price: null
          },
          {
            min_tokens: 200000,
            max_tokens: null,
            tier_label: '',
            input_price: 6e-6,
            output_price: 3e-5,
            cache_write_price: null,
            cache_read_price: null,
            per_request_price: null
          }
        ]
      }
    })
    const wrapper = mountTable([model], 0.5)
    const text = wrapper.text()
    // 区间标签按 token 数生成
    expect(text).toContain('≤200K')
    expect(text).toContain('>200K')
    // 折后:输入 1.5 / 3,输出 7.5 / 15
    expect(text).toContain('$1.50')
    expect(text).toContain('$7.50')
    expect(text).toContain('$15.00')
  })

  it('仅配置区间倍率时按基础价格展示 input/output/cache 各档价格', () => {
    const model = tokenModel({
      pricing: {
        billing_mode: 'token',
        input_price: 10e-6,
        output_price: 50e-6,
        cache_write_price: 12.5e-6,
        cache_write_1h_price: 12.5e-6,
        cache_read_price: 2e-6,
        image_input_price: null,
        image_output_price: null,
        per_request_price: null,
        intervals: [{
          min_tokens: 272000,
          max_tokens: null,
          tier_label: '>272K',
          input_price: null,
          output_price: null,
          cache_write_price: null,
          cache_write_1h_price: null,
          cache_read_price: null,
          input_multiplier: 2,
          output_multiplier: 1.5,
          cache_write_multiplier: 2,
          cache_read_multiplier: 2,
          per_request_price: null
        }]
      },
      official_pricing: null
    })

    const text = mountTable([model], 1).text()
    expect(text).toContain('$20.00')
    expect(text).toContain('$75.00')
    expect(text).toContain('$25.00')
    expect(text).toContain('$4.00')
    model.pricing!.intervals.unshift({
      ...model.pricing!.intervals[0], min_tokens: 0, max_tokens: 272000,
      tier_label: '<=272K', cache_write_multiplier: null, cache_read_multiplier: null
    })
    const cells = mountTable([model], 1).findAll('tbody td')
    expect(cells[4].text()).toContain('$12.50')
    expect(cells[4].text()).toContain('$2.00')
    expect(cells[4].text()).toContain('$25.00')
    expect(cells[4].text()).toContain('$4.00')
  })

  it('生图独立倍率开启时,按图价格 × 独立倍率,不乘分组倍率;倍率列展示独立倍率', () => {
    const model = tokenModel({
      name: 'gpt-image-2',
      pricing: {
        billing_mode: 'image',
        input_price: null,
        output_price: null,
        cache_write_price: null,
        cache_read_price: null,
        image_input_price: null,
        image_output_price: null,
        per_request_price: null,
        intervals: [
          {
            min_tokens: 0,
            max_tokens: null,
            tier_label: '1K',
            input_price: null,
            output_price: null,
            cache_write_price: null,
            cache_read_price: null,
            per_request_price: 0.02
          }
        ]
      },
      official_pricing: null
    })
    const wrapper = mountTable([model], 0.1, null, {
      imageRateIndependent: true,
      imageRateMultiplier: 1
    })
    const text = wrapper.text()
    // 0.02 × 1(独立倍率),而非 0.02 × 0.1
    expect(text).toContain('$0.02')
    expect(text).not.toContain('$0.002')
    // 倍率列展示独立倍率 1x,而非分组倍率 0.1x
    const rateCell = wrapper.findAll('tbody tr td').at(-1)!
    expect(rateCell.text()).toBe('1x')
  })

  it('生图独立倍率关闭时,按图价格仍乘分组/专属生效倍率', () => {
    const model = tokenModel({
      name: 'gpt-image-2',
      pricing: {
        billing_mode: 'image',
        input_price: null,
        output_price: null,
        cache_write_price: null,
        cache_read_price: null,
        image_input_price: null,
        image_output_price: null,
        per_request_price: 0.2,
        intervals: []
      },
      official_pricing: null
    })
    const wrapper = mountTable([model], 0.1, null, { imageRateIndependent: false })
    const text = wrapper.text()
    expect(text).toContain('$0.02')
    const rateCell = wrapper.findAll('tbody tr td').at(-1)!
    expect(rateCell.text()).toBe('0.1x')
  })

  it('按图模型主行展示阶梯芯片,不把 image_output_price(每 token)当按次价', () => {
    const model = tokenModel({
      name: 'gpt-image-2',
      pricing: {
        billing_mode: 'image',
        input_price: null,
        output_price: null,
        cache_write_price: null,
        cache_read_price: null,
        image_input_price: null,
        // 每 token 图片输出价:不应被当作按次单价展示
        image_output_price: 3e-5,
        per_request_price: null,
        intervals: [
          {
            min_tokens: 0,
            max_tokens: null,
            tier_label: '1K',
            input_price: null,
            output_price: null,
            cache_write_price: null,
            cache_read_price: null,
            per_request_price: 0.01
          },
          {
            min_tokens: 0,
            max_tokens: null,
            tier_label: '2K',
            input_price: null,
            output_price: null,
            cache_write_price: null,
            cache_read_price: null,
            per_request_price: 0.02
          }
        ]
      },
      official_pricing: null
    })
    const wrapper = mountTable([model], 0.1)
    const text = wrapper.text()
    expect(text).toContain('modelPlaza.table.perImage')
    // 芯片:1K $0.001 / 2K $0.002,单位后缀内嵌(按图 → / 张)
    expect(text).toContain('1K')
    expect(text).toContain('$0.001')
    expect(text).toContain('2K')
    expect(text).toContain('$0.002')
    expect(text).toContain('modelPlaza.table.perUnitImage')
    // 旧 bug:image_output_price × 0.1 = 0.000003 被当按次价
    expect(text).not.toContain('$0.000003')
  })

  it('Composite 分组中相同模型名按具体平台分别展示徽章', () => {
    const anthropic = tokenModel({ name: 'shared-model', platform: 'anthropic' })
    const openai = tokenModel({ name: 'shared-model', platform: 'openai' })
    const wrapper = mount(PlazaModelPricingTable, {
      props: {
        models: [anthropic, openai],
        platform: 'composite',
        rateMultiplier: 1
      }
    })

    const rows = wrapper.findAll('tbody tr')
    expect(rows).toHaveLength(2)
    expect(rows.map((row) => row.find('td').text())).toEqual([
      'shared-modelAnthropic',
      'shared-modelOpenAI'
    ])
    expect(wrapper.text()).toContain('Anthropic')
    expect(wrapper.text()).toContain('OpenAI')
  })

  it('团队直连报价只应用一次账号售价与所有者倍率，倍率列隐藏浮点误差', () => {
    const model = tokenModel({ name: 'video', rate_multiplier: 0.4 * 1.51, official_pricing: null })
    model.pricing!.billing_mode = 'video'
    model.pricing!.video_price_per_second = 4
    const wrapper = mountTable([model], 0.151, 0.151 * 1.51)
    expect(wrapper.text()).toContain('$2.416')
    expect(wrapper.findAll('tbody tr td').at(-1)!.text()).toBe('0.604x')
  })

  it('动态报价使用目标分组倍率，其余模型仍按用户专属倍率', () => {
    const managed = tokenModel({ name: 'managed', rate_multiplier: 0.3 })
    const plain = tokenModel({ name: 'plain' })
    const wrapper = mountTable([managed, plain], 1, 0.8)
    const rows = wrapper.findAll('tbody tr')
    // managed:3 × 0.3 = 0.9,倍率列只显示 0.3x,不划线
    expect(rows[0].text()).toContain('$0.90')
    expect(rows[0].find('.line-through').exists()).toBe(false)
    expect(rows[0].findAll('td').at(-1)!.text()).toBe('0.3x')
    // plain:按专属倍率 3 × 0.8 = 2.4,划线原倍率
    expect(rows[1].text()).toContain('$2.40')
    expect(rows[1].find('.line-through').text()).toBe('1x')
  })

  it('动态报价使用原分组图片倍率，关闭后使用聚合分组图片倍率', async () => {
    const model = tokenModel({ name: 'gemini-nano-banana-3', rate_multiplier: 0.151, official_pricing: null })
    model.pricing!.billing_mode = 'image'
    model.pricing!.per_request_price = 1.5
    const wrapper = mountTable([model], 1, null, { imageRateIndependent: true, imageRateMultiplier: 0.5 })
    expect(wrapper.findAll('tbody tr td').at(-1)!.text()).toBe('0.151x')
    expect(wrapper.text()).toContain('$0.2265')
    await wrapper.setProps({ models: [{ ...model, rate_multiplier: undefined }] })
    expect(wrapper.findAll('tbody tr td').at(-1)!.text()).toBe('0.5x')
    expect(wrapper.text()).toContain('$0.75')
  })
})

describe('PlazaModelPricingTable 长上下文阶梯', () => {
  function ladderIntervals() {
    return [
      {
        min_tokens: 0,
        max_tokens: 272000,
        tier_label: '≤272K',
        input_price: 5e-6,
        output_price: 3e-5,
        cache_write_price: 6.25e-6,
        cache_read_price: 5e-7,
        per_request_price: null
      },
      {
        min_tokens: 272000,
        max_tokens: null,
        tier_label: '>272K',
        input_price: 1e-5,
        output_price: 4.5e-5,
        cache_write_price: 1.25e-5,
        cache_read_price: 1e-6,
        per_request_price: null
      }
    ]
  }

  function ladderModel(overrides: Partial<PlazaModel> = {}): PlazaModel {
    return tokenModel({
      name: 'gpt-5.6-sol',
      platform: 'openai',
      pricing: {
        billing_mode: 'token',
        input_price: 5e-6,
        output_price: 3e-5,
        cache_write_price: 6.25e-6,
        cache_read_price: 5e-7,
        image_input_price: null,
        image_output_price: null,
        per_request_price: null,
        intervals: ladderIntervals()
      },
      official_pricing: {
        input_price: 5e-6,
        output_price: 3e-5,
        cache_write_price: 6.25e-6,
        cache_read_price: 5e-7,
        intervals: ladderIntervals()
      },
      long_context_basis: 'whole_request',
      ...overrides
    })
  }

  it('实付缓存列按档分行并乘倍率,每档一行与输入/输出列对齐;档位标签只在输入列', () => {
    const wrapper = mountTable([ladderModel()], 0.5)
    const cells = wrapper.findAll('tbody td')
    const cacheCell = cells[4]
    const rows = cacheCell.findAll('.leading-5')
    expect(rows).toHaveLength(2)
    // 写 6.25 × 0.5 / 读 0.5 × 0.5;高档 12.5 × 0.5 / 1 × 0.5
    expect(rows[0].text()).toContain('modelPlaza.table.cacheWriteShort')
    expect(rows[0].text()).toContain('$3.125')
    expect(rows[0].text()).toContain('$0.25')
    expect(rows[1].text()).toContain('$6.25')
    expect(rows[1].text()).toContain('$0.50')
    // 输入列带标签,输出/缓存列只按行对齐不重复标签
    expect(cells[2].text()).toContain('≤272K')
    expect(cells[2].text()).toContain('>272K')
    expect(cells[3].text()).not.toContain('272K')
    expect(cacheCell.text()).not.toContain('272K')
    expect(cells[2].findAll('.leading-5')).toHaveLength(2)
    expect(cells[3].findAll('.leading-5')).toHaveLength(2)
  })

  it('官方三列按 official_pricing.intervals 分档且不乘倍率,不内联 1h', () => {
    const wrapper = mountTable([ladderModel()], 0.5)
    const cells = wrapper.findAll('tbody td')
    expect(cells[6].text()).toContain('≤272K')
    expect(cells[6].text()).toContain('$5.00')
    expect(cells[6].text()).toContain('>272K')
    expect(cells[6].text()).toContain('$10.00')
    expect(cells[7].text()).toContain('$30.00')
    expect(cells[7].text()).toContain('$45.00')
    expect(cells[8].text()).toContain('$6.25')
    expect(cells[8].text()).toContain('$12.50')
    expect(cells[8].text()).toContain('$1.00')
    expect(cells[8].text()).not.toContain('(1h')
  })

  it('整单计价的档位标签带 tooltip;边际计价在模型名旁加徽章并换用边际说明', () => {
    const whole = mountTable([ladderModel()], 1)
    const wholeLabels = whole.findAll('tbody td span[title="modelPlaza.table.tierHint"]')
    expect(wholeLabels.length).toBeGreaterThan(0)
    expect(whole.text()).not.toContain('modelPlaza.table.marginalBadge')

    const marginal = mountTable([ladderModel({ long_context_basis: 'marginal' })], 1)
    const marginalLabels = marginal.findAll('tbody td span[title="modelPlaza.table.tierHintMarginal"]')
    expect(marginalLabels.length).toBeGreaterThan(0)
    expect(marginal.findAll('tbody td')[0].text()).toContain('modelPlaza.table.marginalBadge')
  })

  it('无标签的多档按区间生成统一形态(≤上限 / >下限),并按下限升序展示', () => {
    const model = ladderModel({
      pricing: {
        ...ladderModel().pricing!,
        // 故意乱序:展示必须按上下文从低到高
        intervals: [
          { ...ladderIntervals()[1], min_tokens: 1000000, tier_label: '' },
          { ...ladderIntervals()[0], min_tokens: 100000, max_tokens: 200000, tier_label: '' },
          { ...ladderIntervals()[0], max_tokens: 100000, tier_label: '' },
          { ...ladderIntervals()[1], min_tokens: 200000, max_tokens: 1000000, tier_label: '' }
        ]
      }
    })
    const rows = mountTable([model], 1).findAll('tbody td')[2].findAll('.leading-5')
    expect(rows.map((r) => r.text().split(/\s+/)[0])).toEqual(['≤100K', '≤200K', '≤1M', '>1M'])
  })

  it('官方无 intervals 字段(旧响应)时官方列保持平价,实付无阶梯时缓存列保持两行', () => {
    const wrapper = mountTable([tokenModel()], 1)
    const cells = wrapper.findAll('tbody td')
    expect(cells[4].text()).toContain('modelPlaza.table.cacheWrite')
    expect(cells[4].text()).toContain('modelPlaza.table.cacheRead')
    expect(cells[4].findAll('.leading-5')).toHaveLength(0)
    expect(cells[8].text()).toContain('(1h')
  })
})

describe('PlazaModelPricingTable 分时计价', () => {
  function timePricedModel() {
    return tokenModel({
      name: 'deepseek-chat',
      platform: 'deepseek',
      time_pricing: {
        timezone: 'Asia/Shanghai',
        periods: [
          { start_time: '00:30', end_time: '08:30:00', multiplier: 0.5 },
          { start_time: '18:00', end_time: '22:00', multiplier: 1.2 }
        ]
      }
    })
  }

  it('动态报价已含个人倍率，分时折扣后的小额价格仍保留精度', () => {
    const model = timePricedModel()
    model.rate_multiplier = 0.004 // 接口已计算 0.04 × 0.1
    model.pricing!.input_price = 1e-5
    model.time_pricing!.periods[0].multiplier = 0.1
    const rows = mountTable([model], 1, 0.1).findAll('tbody tr')
    expect(rows[0].findAll('td')[2].text()).toBe('$0.04')
    const night = rows[1].findAll('td')
    expect(night[2].text()).toBe('$0.004')
    expect(night.at(-1)!.text()).toBe('0.0004x')
  })

  it('有分时倍率的模型展开为标准行 + 每时段一行,时段行价格按倍率折算且倍率列显示生效倍率', () => {
    const wrapper = mountTable([timePricedModel(), tokenModel({ name: 'next' })], 0.8)
    const trs = wrapper.findAll('tbody tr')
    expect(trs).toHaveLength(4)
    expect(trs[3].get('td').text()).toBe('next')

    // 标准行:输入 3 × 0.8
    const baseCells = trs[0].findAll('td')
    expect(baseCells[0].text()).toBe('deepseek-chat')
    expect(baseCells[2].text()).toContain('$2.40')
    expect(baseCells[9].text()).toContain('0.8x')

    // 夜间时段行:输入 3 × 0.8 × 0.5,倍率 0.4x,标注时段不含时区
    const nightCells = trs[1].findAll('td')
    expect(nightCells[0].text()).toContain('deepseek-chat')
    expect(nightCells[0].text()).toContain('00:30–08:30')
    expect(nightCells[0].text()).not.toContain('Asia/Shanghai')
    // 时区只放在 tooltip 里(i18n mock 不做插值,这里只断言挂了说明)
    expect(nightCells[0].find('[title="modelPlaza.table.timePricingRowHint"]').exists()).toBe(true)
    expect(nightCells[2].text()).toContain('$1.20')
    expect(nightCells[3].text()).toContain('$6.00')
    expect(nightCells[4].text()).toContain('$1.50')
    expect(nightCells[9].text()).toContain('0.4x')

    // 晚高峰行:3 × 0.8 × 1.2 = 2.88,倍率 0.96x
    const peakCells = trs[2].findAll('td')
    expect(peakCells[0].text()).toContain('18:00–22:00')
    expect(peakCells[2].text()).toContain('$2.88')
    expect(peakCells[9].text()).toContain('0.96x')

    // 官方列不受时段影响
    expect(nightCells[6].text()).toContain('$3.00')
  })

  it('仅工作日生效时时段行带工作日前缀,tooltip 换用周末回落文案', () => {
    const model = timePricedModel()
    model.time_pricing!.weekdays_only = true
    const wrapper = mountTable([model], 1)
    const trs = wrapper.findAll('tbody tr')
    expect(trs).toHaveLength(3)

    const nightCells = trs[1].findAll('td')
    expect(nightCells[0].text()).toContain('modelPlaza.table.timePricingWeekdays')
    expect(nightCells[0].text()).toContain('00:30–08:30')
    expect(nightCells[0].find('[title="modelPlaza.table.timePricingRowHintWeekdays"]').exists()).toBe(true)
    expect(nightCells[0].find('[title="modelPlaza.table.timePricingRowHint"]').exists()).toBe(false)
  })

  it('每日生效(无 weekdays_only)不渲染工作日前缀', () => {
    const wrapper = mountTable([timePricedModel()], 1)
    expect(wrapper.find('tbody').text()).not.toContain('modelPlaza.table.timePricingWeekdays')
    expect(wrapper.find('[title="modelPlaza.table.timePricingRowHint"]').exists()).toBe(true)
  })

  it('分组启用高峰倍率时时段行 tooltip 追加高峰披露,价格与倍率列保持不含高峰的口径', () => {
    const wrapper = mountTable([timePricedModel()], 0.8, null, {
      peakWindow: '14:00-18:00 ×1.5 (UTC+08:00)',
      peakRateMultiplier: 1.5
    })
    const nightCells = wrapper.findAll('tbody tr')[1].findAll('td')
    const title = nightCells[0].find('[title*="modelPlaza.table.timePricingRowHint"]').attributes('title')
    expect(title).toContain('modelPlaza.table.timePricingRowHintPeak')
    // 行内数字仍是 基础倍率 × 时段倍率(0.8 × 0.5),高峰只进披露不进价格
    expect(nightCells[2].text()).toContain('$1.20')
    expect(nightCells[9].text()).toContain('0.4x')
  })

  it('分组未启用高峰(peakWindow 缺省)时 tooltip 不含高峰披露', () => {
    const wrapper = mountTable([timePricedModel()], 1)
    const badge = wrapper.find('[title*="modelPlaza.table.timePricingRowHint"]')
    expect(badge.attributes('title')).not.toContain('modelPlaza.table.timePricingRowHintPeak')
  })

  it('无分时倍率时只有一行,不渲染时段标注', () => {
    const wrapper = mountTable([tokenModel()], 1)
    expect(wrapper.findAll('tbody tr')).toHaveLength(1)
    expect(wrapper.find('[title*="modelPlaza.table.timePricingRowHint"]').exists()).toBe(false)
  })
})

describe('PlazaModelPricingTable 上游状态与官方价列', () => {
  const videoModel = () => tokenModel({
    name: 'video-model', description: 'Video description',
    // 即使旧接口传回官方 token 价，也不能展示在视频行。
    pricing: { ...tokenModel().pricing!, billing_mode: 'video', video_price_per_second: 0.1 }
  })

  it('uses real task outcomes in order rather than reconstructing tasks from the rate', () => {
    const model = tokenModel({ description: 'A model', status: {
      level: 'ok', success_rate: 90, window_minutes: 1440, updated_at: '2026-11-27T07:00:00Z',
      completion_seconds: 182, completion_statistic: 'mean',
      history: { kind: 'tasks', states: ['down', 'ok', 'ok'] }
    } })
    language.value = 'zh'
    try {
      const wrapper = mountTable([model], 1)
      expect(wrapper.findAll('thead th')[1].text()).toBe('线路状态')
      const cells = wrapper.findAll('tbody td')
      expect(cells[0].text()).toBe(model.name)
      expect(cells[5].text()).toBe('A model')
      const status = cells[1]
      expect(status.text()).toContain('运行正常')
      expect(status.text()).toContain('成功 2/3')
      expect(status.text()).toContain('最近 3 次任务 · 平均生成 3 分 2 秒')
      expect(status.get('[role="img"]').attributes('aria-label')).toBe('从旧到新：不可用 · 运行正常 · 运行正常')
      expect(status.find('[title]').exists()).toBe(false)
    } finally {
      language.value = 'en'
    }
  })

  const snapshot = { window_minutes: 30, updated_at: '2026-11-27T07:00:00Z' }

  it('shows legacy summaries including zero, plain health levels, and missing data without inventing history', () => {
    const wrapper = mountTable([
      tokenModel({ name: 'rate', status: { ...snapshot, level: 'down', success_rate: 0, completion_seconds: 15 } }),
      tokenModel({ name: 'level', status: { ...snapshot, level: 'degraded' } }),
      tokenModel({ name: 'absent' })
    ], 1)
    const [rate, level, absent] = wrapper.findAll('tbody td:nth-child(2)')
    expect(rate.text()).toContain('Unavailable')
    expect(rate.text()).toContain('Success rate 0%')
    expect(rate.text()).toContain('Window up to 30m · Generation ~15s')
    expect(level.text()).toMatch(/^Degraded\s*Updated/)
    expect(level.text()).not.toMatch(/%|task|generation/i)
    expect(level.get('time').attributes('datetime')).toBe(snapshot.updated_at)
    expect(absent.text()).toBe('common.noData')
    expect(wrapper.find('[role="img"]').exists()).toBe(false)
  })

  it.each([
    ['hourly', '3 hourly buckets', 'p50', 'P50 generation'],
    ['health', '3 health checks', 'typical', 'Typical generation']
  ] as const)('labels %s records without treating them as tasks', (kind, history, statistic, duration) => {
    const model = tokenModel({ status: {
      ...snapshot, level: 'degraded', success_rate: 75, completion_seconds: 182, completion_statistic: statistic,
      history: { kind, states: ['down', 'unknown', 'degraded'] }
    } })
    const status = mountTable([model], 1).get('tbody td:nth-child(2)')
    expect(status.text()).toContain('Success rate 75%')
    expect(status.text()).toContain(history)
    expect(status.text()).toContain(`${duration} 3m 2s`)
    expect(status.get('[role="img"]').attributes('aria-label')).toBe('Oldest to newest: Unavailable · Unknown · Degraded')
    expect(status.text()).not.toMatch(/task|Succeeded|\d+\/\d+/)
  })

  it('counts zero successful tasks and limits the strip to the latest 20 real outcomes', () => {
    const model = tokenModel({ status: { ...snapshot, level: 'down', success_rate: 10,
      history: { kind: 'tasks', states: ['ok', ...Array<'down'>(20).fill('down')] }
    } })
    const status = mountTable([model], 1).get('tbody td:nth-child(2)')
    expect(status.text()).toContain('Succeeded 0/20')
    expect(status.text()).toContain('Last 20 tasks')
    expect(status.get('[role="img"]').element.children).toHaveLength(20)
  })

  it('纯媒体表隐藏官方价列并收窄', () => {
    const wrapper = mountTable([videoModel()], 1)

    expect(wrapper.find('colgroup').exists()).toBe(false)
    const headers = wrapper.get('thead tr').findAll('th')
    expect(headers.map(th => th.text())).toEqual([
      'modelPlaza.table.model', 'Route status', 'modelPlaza.table.paidPrice',
      'modelPlaza.table.description', 'modelPlaza.table.rate'
    ])
    expect(headers.every(th => th.element.colSpan === 1)).toBe(true)
    expect(wrapper.findAll('thead tr')).toHaveLength(1)
    const cells = wrapper.get('tbody tr').findAll('td')
    expect(cells.map(td => td.text())).toEqual([
      expect.stringContaining('video-model'), 'common.noData', expect.stringContaining('$0.10'), 'Video description', '1x'
    ])
    expect(cells.every(td => td.element.colSpan === 1)).toBe(true)
  })

  it('混合表保留 token 列宽，视频行用一个跨三列的官方价占位', () => {
    const wrapper = mountTable([videoModel(), tokenModel()], 1)

    expect(wrapper.findAll('col')).toHaveLength(10)
    expect(wrapper.get('thead').text()).toContain('modelPlaza.table.officialPrice')
    const [videoRow, tokenRow] = wrapper.findAll('tbody tr')
    expect(tokenRow.findAll('td')).toHaveLength(10)
    const videoCells = videoRow.findAll('td')
    expect(videoCells.map(td => td.text())).toEqual([
      expect.stringContaining('video-model'), 'common.noData', expect.stringContaining('$0.10'), 'Video description', '-', '1x'
    ])
    expect(videoCells.map(td => td.element.colSpan)).toEqual([1, 1, 3, 1, 3, 1])
  })
})
