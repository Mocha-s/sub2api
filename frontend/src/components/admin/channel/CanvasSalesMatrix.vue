<template>
  <div class="space-y-2">
    <label class="block">
      <span class="input-label">{{ t('admin.channels.form.canvasSaleMode') }}</span>
      <select v-model="family.billing_mode" data-canvas-billing-mode class="input">
        <option value="video">{{ t('admin.channels.form.canvasPerSecond') }}</option>
        <option value="per_request">{{ t('admin.channels.form.canvasPerRequest') }}</option>
      </select>
    </label>
    <table class="w-full text-left text-sm">
      <caption class="pb-1 text-left text-xs text-gray-500">{{ t('admin.channels.form.canvasSaleHint') }}</caption>
      <thead><tr><th scope="col">{{ t('admin.channels.form.resolution') }}</th><th v-for="field in canvasPriceFields" :key="field" scope="col">{{ column(field) }} ({{ unit }})</th></tr></thead>
      <tbody>
        <tr v-for="(tier, index) in family.sales_pricing.tiers" :key="tier.tier_label">
          <th scope="row" class="pr-2">{{ tier.tier_label }}</th>
          <td v-for="field in canvasPriceFields" :key="field" class="p-1 align-top">
            <input v-model.number="tier[field]" type="number" min="0" step="any" class="input" :aria-label="`${tier.tier_label} ${column(field)} (${unit})`" :data-canvas-price="`${tier.tier_label}:${field === 'price_usd' ? 'standard' : 'reference'}`" />
            <small v-if="tier[field] === 0">{{ t('admin.channels.form.canvasFree') }}</small>
          </td>
          <td v-if="!canvasRequiredTiers.some(t => t === tier.tier_label)"><button type="button" class="btn btn-secondary" :aria-label="`${t('common.remove')} ${tier.tier_label}`" @click="family.sales_pricing.tiers.splice(index, 1)">{{ t('common.remove') }}</button></td>
        </tr>
      </tbody>
    </table>
    <button v-for="label in available" :key="label" type="button" class="btn btn-secondary mr-2" @click="family.sales_pricing.tiers.push(blankCanvasTier(label))">+ {{ label }}</button>
  </div>
</template>
<script setup lang="ts">
import { computed } from 'vue'
import { useI18n } from 'vue-i18n'
import { blankCanvasTier, canvasOptionalTiers, canvasPriceFields, canvasRequiredTiers, type CanvasFamilyDraft, type CanvasPriceField } from './canvasSalesPricing'
const family = defineModel<CanvasFamilyDraft>({ required: true })
const { t } = useI18n()
const available = computed(() => canvasOptionalTiers.filter(l => !family.value.sales_pricing.tiers.some(row => row.tier_label === l)))
const unit = computed(() => t(family.value.billing_mode === 'video' ? 'admin.channels.form.canvasPerSecond' : 'admin.channels.form.canvasPerRequest'))
const column = (field: CanvasPriceField) => t(field === 'price_usd' ? 'admin.channels.form.canvasStandardPrice' : 'admin.channels.form.canvasReferencePrice')
</script>
