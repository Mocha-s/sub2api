<template>
  <div class="rounded-lg border border-gray-200 bg-gray-50 p-3 dark:border-dark-600 dark:bg-dark-800">
    <!-- Collapsed summary header (clickable) -->
    <div
      class="flex cursor-pointer select-none items-center gap-2"
      @click="collapsed = !collapsed"
    >
      <Icon
        :name="collapsed ? 'chevronRight' : 'chevronDown'"
        size="sm"
        :stroke-width="2"
        class="flex-shrink-0 text-gray-400 transition-transform duration-200"
      />

      <!-- Summary: model tags + billing badge -->
      <div v-if="collapsed" class="flex min-w-0 flex-1 items-center gap-2 overflow-hidden">
        <!-- Compact model tags (show first 3) -->
        <div class="flex min-w-0 flex-1 flex-wrap items-center gap-1">
          <span
            v-for="(m, i) in entry.models.slice(0, 3)"
            :key="i"
            class="inline-flex shrink-0 rounded px-1.5 py-0.5 text-xs"
            :class="getPlatformTagClass(props.platform || '')"
          >
            {{ m }}
          </span>
          <span
            v-if="entry.models.length > 3"
            class="whitespace-nowrap text-xs text-gray-400"
          >
            +{{ entry.models.length - 3 }}
          </span>
          <span
            v-if="entry.models.length === 0"
            class="text-xs italic text-gray-400"
          >
            {{ t('admin.channels.form.noModels') }}
          </span>
        </div>

        <!-- Billing mode badge -->
        <span
          class="flex-shrink-0 rounded-full bg-primary-100 px-2 py-0.5 text-xs font-medium text-primary-700 dark:bg-primary-900/30 dark:text-primary-300"
        >
          {{ billingModeLabel }}
        </span>
      </div>

      <!-- Expanded: show the label "Pricing Entry" or similar -->
      <div v-else class="flex-1 text-xs font-medium text-gray-500 dark:text-gray-400">
        {{ t('admin.channels.form.pricingEntry') }}
      </div>

      <!-- Remove button (always visible, stop propagation) -->
      <button
        type="button"
        @click.stop="emit('remove')"
        class="flex-shrink-0 rounded p-1 text-gray-400 hover:text-red-500"
      >
        <Icon name="trash" size="sm" />
      </button>
    </div>

    <template v-if="upstreamModels">
      <div v-for="model in entry.models" :key="model" class="flex flex-wrap gap-1">
        <span v-for="id in upstreamModels(model)" :key="id" class="badge badge-gray mt-1 break-all">
          {{ model }} → {{ t('modelPlaza.upstreamModel', { id }) }}
        </span>
      </div>
    </template>

    <!-- Expandable content with transition -->
    <div
      class="collapsible-content"
      :class="{ 'collapsible-content--collapsed': collapsed }"
    >
      <div class="collapsible-inner">
        <!-- Header: Models + Billing Mode -->
        <div class="mt-3 flex items-start gap-2">
          <div class="flex-1">
            <label class="text-xs font-medium text-gray-500 dark:text-gray-400">
              {{ t('admin.channels.form.models') }} <span class="text-red-500">*</span>
            </label>
            <ModelTagInput
              :models="entry.models"
              :platform="props.platform"
              @update:models="onModelsUpdate($event)"
              :placeholder="t('admin.channels.form.modelsPlaceholder')"
              class="mt-1"
            />
          </div>
          <div class="w-40">
            <label class="text-xs font-medium text-gray-500 dark:text-gray-400">
              {{ t('admin.channels.form.billingMode') }}
            </label>
            <Select
              :modelValue="entry.billing_mode"
              @update:modelValue="emit('update', {
                ...entry,
                billing_mode: $event as BillingMode,
                video_default_seconds: isVideoBillingMode(String($event)) && entry.video_default_seconds == null
                  ? 10
                  : entry.video_default_seconds,
                intervals: [],
                time_pricing: { ...entry.time_pricing, periods: [] },
              })"
              :options="billingModeOptions"
              class="mt-1"
            />
          </div>
        </div>

        <div v-if="showDescription" class="mt-3">
          <div class="flex items-center justify-between">
            <label :for="descriptionInputId" class="text-xs font-medium text-gray-500 dark:text-gray-400">
              {{ t('admin.channels.form.pricingDescription') }}
            </label>
            <span data-test="pricing-description-count" class="text-xs text-gray-400 dark:text-dark-500">
              {{ descriptionLength }}/500
            </span>
          </div>
          <textarea
            :id="descriptionInputId"
            data-test="pricing-description"
            :value="entry.description || ''"
            :placeholder="t('admin.channels.form.pricingDescriptionPlaceholder')"
            maxlength="500"
            rows="2"
            class="input mt-1 resize-y text-sm"
            @input="updateDescription(($event.target as HTMLTextAreaElement).value)"
          />
        </div>

        <!-- Token mode -->
        <div v-if="entry.billing_mode === 'token'">
          <!-- Default prices (fallback when no interval matches) -->
          <label class="mt-3 block text-xs font-medium text-gray-500 dark:text-gray-400">
            {{ t('admin.channels.form.defaultPrices') }}
            <span class="ml-1 font-normal text-gray-400">$/MTok</span>
          </label>
          <div class="pricing-default-grid mt-1 grid gap-2">
            <div>
              <label class="text-xs text-gray-400">{{ t('admin.channels.form.inputPrice') }}</label>
              <input :value="entry.input_price" @input="emitField('input_price', ($event.target as HTMLInputElement).value)"
                type="number" step="any" min="0" class="input mt-0.5 text-sm" :placeholder="t('admin.channels.form.pricePlaceholder')" />
            </div>
            <div>
              <label class="text-xs text-gray-400">{{ t('admin.channels.form.outputPrice') }}</label>
              <input :value="entry.output_price" @input="emitField('output_price', ($event.target as HTMLInputElement).value)"
                type="number" step="any" min="0" class="input mt-0.5 text-sm" :placeholder="t('admin.channels.form.pricePlaceholder')" />
            </div>
            <div>
              <label class="text-xs text-gray-400">{{ t('admin.channels.form.cacheWrite5mPrice') }}</label>
              <input :value="entry.cache_write_price" @input="emitField('cache_write_price', ($event.target as HTMLInputElement).value)"
                type="number" step="any" min="0" class="input mt-0.5 text-sm" :placeholder="t('admin.channels.form.pricePlaceholder')" />
            </div>
            <div>
              <label class="text-xs text-gray-400">{{ t('admin.channels.form.cacheWrite1hPrice') }}</label>
              <input :value="entry.cache_write_1h_price" @input="emitField('cache_write_1h_price', ($event.target as HTMLInputElement).value)"
                type="number" step="any" min="0" class="input mt-0.5 text-sm" :placeholder="t('admin.channels.form.pricePlaceholder')" />
            </div>
            <div>
              <label class="text-xs text-gray-400">{{ t('admin.channels.form.cacheReadPrice') }}</label>
              <input :value="entry.cache_read_price" @input="emitField('cache_read_price', ($event.target as HTMLInputElement).value)"
                type="number" step="any" min="0" class="input mt-0.5 text-sm" :placeholder="t('admin.channels.form.pricePlaceholder')" />
            </div>
            <div>
              <label class="text-xs text-gray-400">{{ t('admin.channels.form.imageInputPrice') }}</label>
              <input :value="entry.image_input_price" @input="emitField('image_input_price', ($event.target as HTMLInputElement).value)"
                type="number" step="any" min="0" class="input mt-0.5 text-sm" :placeholder="t('admin.channels.form.pricePlaceholder')" />
            </div>
            <div>
              <label class="text-xs text-gray-400">{{ t('admin.channels.form.imageTokenPrice') }}</label>
              <input :value="entry.image_output_price" @input="emitField('image_output_price', ($event.target as HTMLInputElement).value)"
                type="number" step="any" min="0" class="input mt-0.5 text-sm" :placeholder="t('admin.channels.form.pricePlaceholder')" />
            </div>
          </div>

          <div v-if="enableTierMultipliers" class="mt-3 grid max-w-md grid-cols-1 gap-2 sm:grid-cols-2">
            <div>
              <label class="text-xs text-gray-400">{{ t('admin.channels.form.fastMultiplier') }}</label>
              <input :value="entry.fast_multiplier" @input="emitField('fast_multiplier', ($event.target as HTMLInputElement).value)"
                type="number" step="any" min="0.000001" class="input mt-0.5 text-sm" :placeholder="t('admin.channels.form.multiplierPlaceholder')" />
            </div>
            <div>
              <label class="text-xs text-gray-400">{{ t('admin.channels.form.flexMultiplier') }}</label>
              <input :value="entry.flex_multiplier" @input="emitField('flex_multiplier', ($event.target as HTMLInputElement).value)"
                type="number" step="any" min="0.000001" class="input mt-0.5 text-sm" :placeholder="t('admin.channels.form.multiplierPlaceholder')" />
            </div>
          </div>

          <!-- Channel token intervals; the group long-context toggle controls whether tiers apply. -->
          <div v-if="!hideTokenIntervals" class="mt-3">
            <div class="flex items-center justify-between">
              <label class="text-xs font-medium text-gray-500 dark:text-gray-400">
                {{ t('admin.channels.form.intervals') }}
                <span class="ml-1 font-normal text-gray-400">(min, max]</span>
              </label>
              <button type="button" @click="addInterval" class="text-xs text-primary-600 hover:text-primary-700">
                + {{ t('admin.channels.form.addInterval') }}
              </button>
            </div>
            <div v-if="entry.intervals && entry.intervals.length > 0" class="mt-2 space-y-2">
              <IntervalRow
                v-for="(iv, idx) in entry.intervals"
                :key="idx"
                :interval="iv"
                :mode="entry.billing_mode"
                :enable-multipliers="enableTierMultipliers"
                @update="updateInterval(idx, $event)"
                @remove="removeInterval(idx)"
              />
            </div>
          </div>

          <TimePricingSection
            v-if="enableTimePricing"
            :model-value="entry.time_pricing"
            @update:model-value="emit('update', { ...entry, time_pricing: $event })"
          />
        </div>

        <!-- Per-request mode -->
        <div v-else-if="entry.billing_mode === 'per_request'">
          <!-- Default per-request price -->
          <label class="mt-3 block text-xs font-medium text-gray-500 dark:text-gray-400">
            {{ t('admin.channels.form.defaultPerRequestPrice') }}
            <span class="ml-1 font-normal text-gray-400">$</span>
          </label>
          <div class="mt-1 w-48">
            <input :value="entry.per_request_price" @input="emitField('per_request_price', ($event.target as HTMLInputElement).value)"
              type="number" step="any" min="0" class="input text-sm" :placeholder="t('admin.channels.form.pricePlaceholder')" />
          </div>

          <!-- Tiers -->
          <div v-if="!fixedMedia" class="mt-3 flex items-center justify-between">
            <label class="text-xs font-medium text-gray-500 dark:text-gray-400">
              {{ t('admin.channels.form.requestTiers') }}
            </label>
            <button type="button" @click="addInterval" class="text-xs text-primary-600 hover:text-primary-700">
              + {{ t('admin.channels.form.addTier') }}
            </button>
          </div>
          <div v-if="entry.intervals && entry.intervals.length > 0" class="mt-2 space-y-2">
            <IntervalRow
              v-for="(iv, idx) in entry.intervals"
              :key="idx"
              :interval="iv"
              :mode="entry.billing_mode"
              @update="updateInterval(idx, $event)"
              @remove="removeInterval(idx)"
            />
          </div>
          <div v-else-if="!fixedMedia" class="mt-2 rounded border border-dashed border-gray-300 p-3 text-center text-xs text-gray-400 dark:border-dark-500">
            {{ t('admin.channels.form.noTiersYet') }}
          </div>
        </div>

        <!-- Image mode -->
        <div v-else-if="entry.billing_mode === 'image'">
          <label class="mt-3 block text-xs font-medium text-gray-500 dark:text-gray-400">
            {{ t('admin.channels.form.defaultImagePrice') }}
            <span class="ml-1 font-normal text-gray-400">$</span>
          </label>
          <div class="mt-1 w-48">
            <input :value="entry.per_request_price" @input="emitField('per_request_price', ($event.target as HTMLInputElement).value)"
              type="number" step="any" min="0" class="input text-sm" :placeholder="t('admin.channels.form.pricePlaceholder')" />
          </div>

          <!-- Image tiers -->
          <div v-if="!fixedMedia" class="mt-3 flex items-center justify-between">
            <label class="text-xs font-medium text-gray-500 dark:text-gray-400">
              {{ t('admin.channels.form.imageTiers') }}
            </label>
            <button type="button" @click="addMediaTier" class="text-xs text-primary-600 hover:text-primary-700">
              + {{ t('admin.channels.form.addTier') }}
            </button>
          </div>
          <div v-if="entry.intervals && entry.intervals.length > 0" class="mt-2 space-y-2">
            <IntervalRow
              v-for="(iv, idx) in entry.intervals"
              :key="idx"
              :interval="iv"
              :mode="entry.billing_mode"
              :input-id-prefix="`${props.inputIdPrefix}-interval-${idx}`"
              @update="updateInterval(idx, $event)"
              @remove="removeInterval(idx)"
            />
          </div>
        </div>

        <!-- Audio mode -->
        <div v-else-if="entry.billing_mode === 'audio'" class="mt-3">
          <label class="block text-xs font-medium text-gray-500 dark:text-gray-400">
            {{ t('admin.channels.form.audioPrices') }} <span class="ml-1 font-normal text-gray-400">USD</span>
          </label>
          <p class="mt-1 text-xs text-gray-400 dark:text-dark-400">{{ t('admin.channels.form.audioPricesHint') }}</p>
          <div class="mt-2 space-y-2">
            <div v-for="key in Object.keys(entry.audio_model_prices || {})" :key="key" class="flex items-end gap-2">
              <label class="min-w-0 flex-1 text-xs text-gray-500 dark:text-gray-400">
                {{ t('admin.channels.form.audioPriceKey') }}
                <input
                  :value="key"
                  :aria-label="t('admin.channels.form.audioPriceKeyLabel')"
                  data-audio-price-key
                  class="input mt-0.5 text-sm"
                  @change="renameAudioModelPrice(key, ($event.target as HTMLInputElement).value)"
                />
              </label>
              <label class="w-36 text-xs text-gray-500 dark:text-gray-400">
                {{ t('admin.channels.form.audioPriceUSD') }}
                <input
                  :value="entry.audio_model_prices?.[key]"
                  :aria-label="t('admin.channels.form.audioPriceLabel', { key })"
                  type="number"
                  step="any"
                  min="0"
                  class="input mt-0.5 text-sm"
                  :placeholder="t('admin.channels.form.pricePlaceholder')"
                  @input="updateAudioModelPrice(key, ($event.target as HTMLInputElement).value)"
                />
              </label>
              <button type="button" class="btn btn-secondary btn-sm" :aria-label="t('common.delete')" @click="removeAudioModelPrice(key)">
                <Icon name="trash" size="sm" />
              </button>
            </div>
            <div class="flex gap-2">
              <input
                v-model="newAudioPriceKey"
                data-test="new-audio-price-key"
                :aria-label="t('admin.channels.form.audioPriceKeyLabel')"
                :placeholder="t('admin.channels.form.audioPriceKeyPlaceholder')"
                class="input min-w-0 flex-1 text-sm"
              />
              <input
                v-model="newAudioPrice"
                data-test="new-audio-price-value"
                :aria-label="t('admin.channels.form.audioPriceUSD')"
                :placeholder="t('admin.channels.form.audioPricePlaceholder')"
                type="number"
                step="any"
                min="0"
                class="input w-36 text-sm"
              />
              <button type="button" data-test="add-audio-price" class="btn btn-secondary btn-sm" @click="addAudioModelPrice">
                {{ t('admin.channels.form.addAudioPrice') }}
              </button>
            </div>
          </div>
        </div>

        <!-- Video mode -->
        <div v-else-if="isVideoBillingMode(entry.billing_mode)">
          <div class="mt-3 grid grid-cols-1 gap-2 sm:grid-cols-4">
            <div>
              <label :for="videoDefaultPriceId" class="text-xs font-medium text-gray-500 dark:text-gray-400">
                {{ t('admin.channels.form.defaultVideoPrice') }}
                <span class="ml-1 font-normal text-gray-400">USD/s</span>
              </label>
              <input :id="videoDefaultPriceId" :value="entry.video_price_per_second" @input="emitField('video_price_per_second', ($event.target as HTMLInputElement).value)"
                type="number" step="any" min="0" class="input mt-0.5 text-sm" :placeholder="t('admin.channels.form.pricePlaceholder')" />
            </div>
            <div v-if="entry.billing_mode === 'video_reference'">
              <label :for="videoReferenceDefaultPriceId" class="text-xs font-medium text-gray-500 dark:text-gray-400">
                {{ t('admin.channels.form.videoReferencePricePerSecond') }}
                <span class="ml-1 font-normal text-gray-400">USD/s</span>
              </label>
              <input :id="videoReferenceDefaultPriceId" :value="entry.video_reference_price_per_second" @input="emitField('video_reference_price_per_second', ($event.target as HTMLInputElement).value)"
                type="number" step="any" min="0" class="input mt-0.5 text-sm" :placeholder="t('admin.channels.form.pricePlaceholder')" />
            </div>
            <div v-if="!fixedMedia">
              <label :for="videoDefaultSecondsId" class="text-xs font-medium text-gray-500 dark:text-gray-400">
                {{ t('admin.channels.form.videoDefaultSeconds') }}
              </label>
              <input :id="videoDefaultSecondsId" :value="entry.video_default_seconds" @input="emitField('video_default_seconds', ($event.target as HTMLInputElement).value)"
                type="number" step="1" min="1" max="3600" required class="input mt-0.5 text-sm" />
            </div>
            <div v-if="!fixedMedia">
              <label :for="videoAllowedSecondsId" class="text-xs font-medium text-gray-500 dark:text-gray-400">
                {{ t('admin.channels.form.videoAllowedSeconds') }}
              </label>
              <input :id="videoAllowedSecondsId" :value="allowedSecondsInput" @focus="allowedSecondsFocused = true" @input="emitAllowedSeconds(($event.target as HTMLInputElement).value)" @blur="normalizeAllowedSeconds"
                type="text" class="input mt-0.5 text-sm" :aria-label="t('admin.channels.form.videoAllowedSeconds')" :placeholder="t('admin.channels.form.videoAllowedSecondsPlaceholder')" />
            </div>
          </div>

          <div v-if="entry.billing_mode === 'video_reference'" class="mt-3">
            <label :for="videoExtraSecondsId" class="text-xs font-medium text-gray-500 dark:text-gray-400">
              {{ t('admin.channels.form.videoExtraSeconds') }}
            </label>
            <input :id="videoExtraSecondsId" :value="entry.video_extra_seconds ?? 0"
              @input="emitField('video_extra_seconds', ($event.target as HTMLInputElement).value)"
              :aria-describedby="`${videoExtraSecondsId}-hint`"
              type="number" step="1" min="0" max="3600" class="input mt-0.5 text-sm sm:max-w-xs" />
            <p :id="`${videoExtraSecondsId}-hint`" class="mt-1 text-xs text-gray-500 dark:text-gray-400">
              {{ t('admin.channels.form.videoExtraSecondsHint') }}
            </p>
          </div>

          <div v-if="!fixedMedia" class="mt-3 flex items-center justify-between">
            <label class="text-xs font-medium text-gray-500 dark:text-gray-400">
              {{ t('admin.channels.form.videoTiers') }}
            </label>
            <button type="button" @click="addMediaTier" class="text-xs text-primary-600 hover:text-primary-700">
              + {{ t('admin.channels.form.addTier') }}
            </button>
          </div>
          <div v-if="entry.intervals && entry.intervals.length > 0" class="mt-2 space-y-2">
            <IntervalRow
              v-for="(iv, idx) in entry.intervals"
              :key="idx"
              :interval="iv"
              :mode="entry.billing_mode"
              :input-id-prefix="`${props.inputIdPrefix}-interval-${idx}`"
              @update="updateInterval(idx, $event)"
              @remove="removeInterval(idx)"
            />
          </div>
        </div>

        <div v-if="!fixedMedia" class="mt-3 border-t border-gray-200 pt-3 dark:border-dark-600" data-testid="reasoning-effort-multipliers">
          <div class="flex items-center justify-between gap-2">
            <label class="text-xs font-medium text-gray-500 dark:text-gray-400">
              {{ t('admin.channels.form.reasoningEffortMultipliers') }}
            </label>
            <button
              v-if="Object.keys(entry.reasoning_effort_multipliers || {}).length"
              type="button"
              class="text-xs text-gray-500 hover:text-red-500"
              @click="emit('update', { ...entry, reasoning_effort_multipliers: null })"
            >
              {{ t('admin.channels.form.clearReasoningEffortMultipliers') }}
            </button>
          </div>
          <p class="mt-1 text-xs text-gray-400">{{ t('admin.channels.form.reasoningEffortMultipliersHint') }}</p>
          <div class="mt-2 grid grid-cols-2 gap-2 sm:grid-cols-4 lg:grid-cols-7">
            <label v-for="effort in REASONING_EFFORT_LEVELS" :key="effort" class="text-xs text-gray-500 dark:text-gray-400">
              {{ effort }}
              <input
                :value="entry.reasoning_effort_multipliers?.[effort]"
                :aria-label="t('admin.channels.form.reasoningEffortMultiplierLabel', { effort })"
                :aria-invalid="!isValidPositiveMultiplier(entry.reasoning_effort_multipliers?.[effort])"
                :data-reasoning-effort="effort"
                @input="updateReasoningEffortMultiplier(effort, ($event.target as HTMLInputElement).value)"
                type="number"
                step="any"
                min="0"
                class="input mt-0.5 text-sm"
                :placeholder="t('admin.channels.form.reasoningEffortMultiplierDefault')"
              />
            </label>
          </div>
          <p v-if="reasoningEffortMultiplierError" role="alert" class="mt-1 text-xs text-red-500">
            {{ reasoningEffortMultiplierError }}
          </p>
        </div>
      </div>
    </div>
  </div>
</template>

<script setup lang="ts">
import { ref, computed, getCurrentInstance, toRaw, watch } from 'vue'
import { useI18n } from 'vue-i18n'
import Select from '@/components/common/Select.vue'
import Icon from '@/components/icons/Icon.vue'
import IntervalRow from './IntervalRow.vue'
import ModelTagInput from './ModelTagInput.vue'
import TimePricingSection from './TimePricingSection.vue'
import type { PricingFormEntry, IntervalFormEntry } from './types'
import { perTokenToMTok, getPlatformTagClass, isValidPositiveMultiplier, validateReasoningEffortMultipliers } from './types'
import { REASONING_EFFORT_LEVELS, isVideoBillingMode, type ReasoningEffortLevel } from '@/constants/channel'
import type { BillingMode } from '@/api/admin/channels'
import channelsAPI from '@/api/admin/channels'

const { t } = useI18n()

const props = withDefaults(defineProps<{
  entry: PricingFormEntry
  platform?: string
  upstreamModels?: (model: string) => string[]
  fixedMedia?: boolean
  disableAudio?: boolean
  hideTokenIntervals?: boolean
  enableTimePricing?: boolean
  enableTierMultipliers?: boolean
  inputIdPrefix?: string
  showDescription?: boolean
}>(), {
  hideTokenIntervals: false,
  enableTimePricing: false,
  enableTierMultipliers: false,
  inputIdPrefix: '',
  showDescription: true,
})

const emit = defineEmits<{
  update: [entry: PricingFormEntry]
  remove: []
}>()

// Collapse state: entries with existing models default to collapsed
const collapsed = ref(props.entry.models.length > 0)
const allowedSecondsInput = ref((props.entry.video_allowed_seconds || []).join(', '))
const allowedSecondsFocused = ref(false)
const newAudioPriceKey = ref('')
const newAudioPrice = ref('')
let lastAllowedSecondsEntry: PricingFormEntry | null = null

watch(() => props.entry, entry => {
  if (allowedSecondsFocused.value && toRaw(entry) === lastAllowedSecondsEntry) return
  allowedSecondsInput.value = (entry.video_allowed_seconds || []).join(', ')
  lastAllowedSecondsEntry = null
})

const billingModeOptions = computed(() => [
  { value: 'token', label: t('admin.channels.billingMode.token') },
  { value: 'per_request', label: t('admin.channels.billingMode.perRequest') },
  { value: 'image', label: t('admin.channels.billingMode.image') },
  { value: 'video', label: t('admin.channels.billingMode.video') },
  { value: 'video_reference', label: t('admin.channels.billingMode.videoReference') },
  { value: 'audio', label: t('admin.channels.billingMode.audio') },
].filter(option => (!props.fixedMedia || ['per_request', 'image', 'video'].includes(option.value)) && (!props.disableAudio || option.value !== 'audio')))

const billingModeLabel = computed(() => {
  const opt = billingModeOptions.value.find(o => o.value === props.entry.billing_mode)
  return opt ? opt.label : props.entry.billing_mode
})

const descriptionLength = computed(() => (props.entry.description || '').length)
const descriptionInputId = computed(() => `${props.inputIdPrefix || `pricing-entry-${getCurrentInstance()?.uid ?? 0}`}-description`)
const videoDefaultPriceId = computed(() => `${props.inputIdPrefix}-video-default-price`)
const videoReferenceDefaultPriceId = computed(() => `${props.inputIdPrefix}-video-reference-default-price`)
const videoExtraSecondsFallbackId = `pricing-entry-${getCurrentInstance()?.uid ?? 0}`
const videoExtraSecondsId = computed(() => `${props.inputIdPrefix || videoExtraSecondsFallbackId}-video-extra-seconds`)
const videoDefaultSecondsId = computed(() => `${props.inputIdPrefix}-video-default-seconds`)
const videoAllowedSecondsId = computed(() => `${props.inputIdPrefix}-video-allowed-seconds`)

const reasoningEffortMultiplierError = computed(() =>
  validateReasoningEffortMultipliers(props.entry.reasoning_effort_multipliers, t)
)

function updateReasoningEffortMultiplier(effort: ReasoningEffortLevel, value: string) {
  const multipliers = { ...props.entry.reasoning_effort_multipliers }
  if (value === '') delete multipliers[effort]
  else multipliers[effort] = value
  emit('update', {
    ...props.entry,
    reasoning_effort_multipliers: Object.keys(multipliers).length ? multipliers : null,
  })
}

function emitField(field: keyof PricingFormEntry, value: string) {
  emit('update', { ...props.entry, [field]: value === '' ? null : value })
}

function updateAudioModelPrice(key: string, value: string) {
  const prices = { ...props.entry.audio_model_prices }
  if (value === '') delete prices[key]
  else prices[key] = value
  emit('update', { ...props.entry, audio_model_prices: prices })
}

function renameAudioModelPrice(oldKey: string, value: string) {
  const key = value.trim()
  if (!key || key === oldKey || props.entry.audio_model_prices?.[key] != null) return
  const prices = { ...props.entry.audio_model_prices }
  prices[key] = prices[oldKey]
  delete prices[oldKey]
  emit('update', { ...props.entry, audio_model_prices: prices })
}

function addAudioModelPrice() {
  const key = newAudioPriceKey.value.trim()
  const price = Number(newAudioPrice.value)
  if (!key || newAudioPrice.value === '' || !Number.isFinite(price) || price < 0 || Object.prototype.hasOwnProperty.call(props.entry.audio_model_prices || {}, key)) return
  emit('update', { ...props.entry, audio_model_prices: { ...props.entry.audio_model_prices, [key]: price } })
  newAudioPriceKey.value = ''
  newAudioPrice.value = ''
}

function removeAudioModelPrice(key: string) {
  const prices = { ...props.entry.audio_model_prices }
  delete prices[key]
  emit('update', { ...props.entry, audio_model_prices: prices })
}

function updateDescription(value: string) {
  emit('update', { ...props.entry, description: value })
}

function addInterval() {
  const intervals = [...(props.entry.intervals || [])]
  intervals.push({
    min_tokens: 0, max_tokens: null, tier_label: '',
    input_price: null, output_price: null, cache_write_price: null,
    cache_write_1h_price: null,
    cache_read_price: null, per_request_price: null,
    input_multiplier: null, output_multiplier: null,
    cache_write_multiplier: null, cache_read_multiplier: null,
    sort_order: intervals.length
  })
  emit('update', { ...props.entry, intervals })
}

function addMediaTier() {
  const intervals = [...(props.entry.intervals || [])]
  const labels = isVideoBillingMode(props.entry.billing_mode)
    ? ['480p', '720p', '1080p']
    : ['1K', '2K', '4K', 'HD']
  intervals.push({
    min_tokens: 0, max_tokens: null, tier_label: labels[intervals.length] || '',
    input_price: null, output_price: null, cache_write_price: null,
    cache_write_1h_price: null,
    cache_read_price: null, per_request_price: null,
    video_price_per_second: null,
    input_multiplier: null, output_multiplier: null,
    cache_write_multiplier: null, cache_read_multiplier: null,
    sort_order: intervals.length
  })
  emit('update', { ...props.entry, intervals })
}

function emitAllowedSeconds(value: string) {
  allowedSecondsInput.value = value
  const seconds = value
    .split(',')
    .map(part => part.trim())
    .filter(part => part !== '')
    .map(Number)
  const updated = { ...props.entry, video_allowed_seconds: seconds }
  lastAllowedSecondsEntry = updated
  emit('update', updated)
}

function normalizeAllowedSeconds() {
  allowedSecondsFocused.value = false
  const seconds = allowedSecondsInput.value
    .split(',')
    .map(part => part.trim())
    .filter(part => part !== '')
    .map(Number)
  allowedSecondsInput.value = seconds.join(', ')
  const updated = { ...props.entry, video_allowed_seconds: seconds }
  lastAllowedSecondsEntry = updated
  emit('update', updated)
}

function updateInterval(idx: number, updated: IntervalFormEntry) {
  const intervals = [...(props.entry.intervals || [])]
  intervals[idx] = updated
  emit('update', { ...props.entry, intervals })
}

function removeInterval(idx: number) {
  const intervals = [...(props.entry.intervals || [])]
  intervals.splice(idx, 1)
  emit('update', { ...props.entry, intervals })
}

async function onModelsUpdate(newModels: string[]) {
  const oldModels = props.entry.models
  emit('update', { ...props.entry, models: newModels })

  // 仅在「空条目首次加入单个模型」时自动填充默认价：
  // 条目已有模型时（即使价格留空、按各模型的官方默认价回退）追加模型不应改写整条价格，
  // 一次加入多个模型也不应把第一个模型的价格套用到整条，否则条目内所有模型都会被静默改价。
  const addedModels = newModels.filter(m => !oldModels.includes(m))
  if (oldModels.length !== 0 || addedModels.length !== 1) return

  // 检查是否所有价格字段都为空
  const e = props.entry
  const hasPrice = e.input_price != null || e.output_price != null ||
                   e.cache_write_price != null || e.cache_write_1h_price != null || e.cache_read_price != null
  if (hasPrice) return

  // 查询第一个新增模型的默认价格
  try {
    const result = await channelsAPI.getModelDefaultPricing(addedModels[0])
    if (result.found) {
      emit('update', {
        ...props.entry,
        models: newModels,
        input_price: perTokenToMTok(result.input_price ?? null),
        output_price: perTokenToMTok(result.output_price ?? null),
        cache_write_price: perTokenToMTok(result.cache_write_price ?? null),
        cache_write_1h_price: perTokenToMTok(result.cache_write_1h_price ?? null),
        cache_read_price: perTokenToMTok(result.cache_read_price ?? null),
        image_input_price: perTokenToMTok(result.image_input_price ?? null),
        image_output_price: perTokenToMTok(result.image_output_price ?? null),
        reasoning_effort_multipliers: props.entry.reasoning_effort_multipliers ?? result.reasoning_effort_multipliers ?? null,
      })
    }
  } catch {
    // 查询失败不影响用户操作
  }
}
</script>

<style scoped>
.pricing-default-grid {
  grid-template-columns: repeat(auto-fit, minmax(8rem, 1fr));
}

.collapsible-content {
  display: grid;
  grid-template-rows: 1fr;
  transition: grid-template-rows 0.25s ease;
}

.collapsible-content--collapsed {
  grid-template-rows: 0fr;
}

.collapsible-inner {
  overflow: hidden;
}
</style>
