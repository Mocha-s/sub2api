import type { CanvasBillingMode, CanvasVideoFamily } from '@/api/admin/channels'

export const canvasRequiredTiers = ['480p', '720p', '1080p'] as const
export const canvasOptionalTiers = ['768p', '4k'] as const
export const canvasTierLabels = [...canvasRequiredTiers, ...canvasOptionalTiers] as readonly string[]
export type CanvasPriceField = 'price_usd' | 'reference_price_usd'
export const canvasPriceFields: readonly CanvasPriceField[] = ['price_usd', 'reference_price_usd']
export type CanvasTierDraft = { tier_label: string } & Record<CanvasPriceField, number | ''>
export interface CanvasFamilyDraft {
  family: string
  billing_mode: CanvasBillingMode
  balanced_min_success_rate: number | ''
  economy_max_usd: number | ''
  sales_pricing: { tiers: CanvasTierDraft[] }
}
const sizeAliases: Record<string, string> = {
  '854x480': '480p', '480x854': '480p', '1280x720': '720p', '720x1280': '720p',
  '1366x768': '768p', '768x1366': '768p', '1920x1080': '1080p', '1080x1920': '1080p',
  '3840x2160': '4k', '2160x3840': '4k', '2160p': '4k',
}
export const blankCanvasTier = (tier_label: string): CanvasTierDraft => ({ tier_label, price_usd: '', reference_price_usd: '' })
export function canvasFamilyDraft(f?: CanvasVideoFamily): CanvasFamilyDraft {
  const tiers: CanvasTierDraft[] = (Array.isArray(f?.sales_pricing?.tiers) ? f.sales_pricing.tiers : []).flatMap(t => {
    if (!t || typeof t.tier_label !== 'string') return []
    const label = t.tier_label.trim().toLowerCase()
    return [{ tier_label: sizeAliases[label] ?? label, price_usd: typeof t.price_usd === 'number' ? t.price_usd : '', reference_price_usd: typeof t.reference_price_usd === 'number' ? t.reference_price_usd : '' }]
  })
  for (const label of canvasRequiredTiers) if (!tiers.some(t => t.tier_label === label)) tiers.push(blankCanvasTier(label))
  return { family: f?.family ?? '', billing_mode: f?.billing_mode ?? 'video', balanced_min_success_rate: f?.balanced_min_success_rate ?? '', economy_max_usd: f?.economy_max_usd ?? '', sales_pricing: { tiers } }
}

export function validCanvasFamily(f: CanvasFamilyDraft): boolean {
  const labels = new Set(f.sales_pricing.tiers.map(t => t.tier_label))
  return /^seedance-\d{1,3}\.\d{1,3}(?:-[a-z0-9]{1,16}){0,3}$/.test(f.family) && !/-(reliable|balanced|economy)$/.test(f.family) &&
    (f.billing_mode === 'video' || f.billing_mode === 'per_request') &&
    typeof f.balanced_min_success_rate === 'number' && f.balanced_min_success_rate > 0 && f.balanced_min_success_rate <= 100 &&
    typeof f.economy_max_usd === 'number' && Number.isFinite(f.economy_max_usd) && f.economy_max_usd > 0 &&
    canvasRequiredTiers.every(t => labels.has(t)) && labels.size === f.sales_pricing.tiers.length &&
    f.sales_pricing.tiers.every(tier => canvasTierLabels.includes(tier.tier_label) && canvasPriceFields.every(k => {
      const value = tier[k]
      return typeof value === 'number' && Number.isFinite(value) && value >= 0
    }))
}
