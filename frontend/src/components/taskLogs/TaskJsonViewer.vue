<template>
  <div>
    <div class="mb-2 flex flex-wrap items-center justify-end gap-2">
      <h5 v-if="title" class="mr-auto font-semibold">{{ title }}</h5>
      <button v-if="hasLongFields" type="button" class="btn btn-ghost btn-sm" :aria-expanded="expanded" @click="expanded = !expanded">
        {{ t(expanded ? 'taskLogs.collapse' : 'taskLogs.expand') }}
      </button>
      <button type="button" class="btn btn-secondary btn-sm text-primary-700 dark:text-primary-300" @click="copyToClipboard(json)">
        <Icon name="copy" size="sm" />{{ t('taskLogs.copyJson') }}
      </button>
    </div>
    <div
      tabindex="0"
      :aria-label="title || t('taskLogs.rawJson')"
      class="max-h-[45vh] overflow-auto rounded-xl border border-gray-200 bg-gray-50 py-3 pr-3 font-mono text-xs leading-5 text-gray-700 focus-visible:ring-2 focus-visible:ring-primary-500 dark:border-dark-600 dark:bg-dark-900 dark:text-dark-200 sm:text-sm sm:leading-6"
    >
      <div v-for="(line, index) in lines" :key="index" class="flex">
        <span class="w-10 shrink-0 select-none pr-3 text-right text-gray-500 dark:text-dark-400 sm:w-12" aria-hidden="true">{{ index + 1 }}</span>
        <code class="min-w-0 whitespace-pre-wrap [overflow-wrap:anywhere]"><span class="text-violet-700 dark:text-violet-300">{{ line.key }}</span><span :class="line.color">{{ !expanded && line.short ? line.short : line.value }}</span>{{ line.comma }}</code>
      </div>
    </div>
  </div>
</template>

<script setup lang="ts">
import { computed, ref } from 'vue'
import { useI18n } from 'vue-i18n'
import { useClipboard } from '@/composables/useClipboard'
import Icon from '@/components/icons/Icon.vue'

const props = defineProps<{ data: object; title?: string }>()
const { t } = useI18n()
const { copyToClipboard } = useClipboard()
const expanded = ref(false)
const json = computed(() => JSON.stringify(props.data, null, 2))

// Pretty-printed JSON puts one key/value pair on each line. Keep the original text for copying.
const lines = computed(() => json.value.split('\n').map(text => {
  const key = text.match(/^\s*(?:"(?:[^"\\]|\\.)*": )?/)?.[0] ?? ''
  const comma = text.endsWith(',') ? ',' : ''
  const value = text.slice(key.length, text.length - comma.length)
  return {
    key, comma, value,
    short: value.length > 180 ? value.slice(0, 160) + '…"' : '',
    color: value.startsWith('"') ? 'text-emerald-700 dark:text-emerald-300'
      : /^[\d-]/.test(value) ? 'text-orange-700 dark:text-orange-300'
        : /^(true|false|null)$/.test(value) ? 'text-blue-700 dark:text-blue-300' : ''
  }
}))
const hasLongFields = computed(() => lines.value.some(line => line.short))
</script>
