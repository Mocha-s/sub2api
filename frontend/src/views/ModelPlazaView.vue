<template>
  <!-- 后台内嵌形态:?embedded=1 且已登录,套完整后台布局 -->
  <AppLayout v-if="isEmbedded">
    <ModelPlazaContent v-bind="content" embedded @load="load" />
  </AppLayout>

  <!-- 独立形态:自带导航条(logo/站名 + 登录/回后台) -->
  <div v-else class="min-h-screen bg-gray-50 dark:bg-dark-950">
    <PlazaNavBar />
    <main class="mx-auto max-w-7xl px-4 py-6 sm:px-6 lg:px-8 lg:py-8">
      <ModelPlazaContent v-bind="content" @load="load" />
    </main>
  </div>
</template>

<script setup lang="ts">
import { computed, onBeforeUnmount, onMounted, ref, watch } from 'vue'
import { useRoute } from 'vue-router'
import AppLayout from '@/components/layout/AppLayout.vue'
import PlazaNavBar from '@/components/modelPlaza/PlazaNavBar.vue'
import ModelPlazaContent from '@/components/modelPlaza/ModelPlazaContent.vue'
import { getModelPlaza, type ModelPlazaResponse } from '@/api/modelPlaza'
import { useAppStore } from '@/stores/app'
import { useAuthStore } from '@/stores/auth'
import { useAdminUpstreamModels } from '@/composables/useAdminUpstreamModels'

const route = useRoute()
const appStore = useAppStore()
const authStore = useAuthStore()

// embedded=1 但未登录(如转发的链接)自动降级为独立形态。
const isEmbedded = computed(() => route.query.embedded === '1' && authStore.isAuthenticated)

const response = ref<ModelPlazaResponse | null>(null)
const upstreamModels = useAdminUpstreamModels(() => !!response.value)
const data = computed(() => {
  if (!authStore.isAdmin || !response.value) return response.value
  return {
    ...response.value,
    groups: response.value.groups.map(group => ({
      ...group,
      models: group.models.map(model => ({
        ...model,
        upstreamIds: upstreamModels([group.id], model.platform, model.name)
      }))
    }))
  }
})
const loading = ref(true)
const loadFailed = ref(false)
const teams = ref<ModelPlazaResponse['pricing_teams']>()
const selectedTeamId = ref<number>()
const content = computed(() => ({
  response: data.value,
  loading: loading.value,
  error: loadFailed.value,
  teams: teams.value,
  selectedTeamId: selectedTeamId.value
}))

let request: AbortController | undefined
async function load(teamId?: number) {
  request?.abort()
  request = new AbortController()
  const { signal } = request
  response.value = null
  selectedTeamId.value = teamId
  loading.value = true
  loadFailed.value = false
  try {
    const result = await getModelPlaza({ signal, teamId })
    if (signal.aborted) return
    teams.value = result.pricing_teams
    selectedTeamId.value = result.pricing_team_id ?? 0
    response.value = result.pricing_team_id
      ? { ...result, groups: result.groups.filter(group => group.subscription_type === 'standard') }
      : result
  } catch {
    if (!signal.aborted) loadFailed.value = true
  } finally {
    if (!signal.aborted) loading.value = false
  }
}

watch(() => authStore.isAuthenticated ? authStore.user?.id : null, () => {
  teams.value = undefined
  void load()
}, { immediate: true })
onMounted(() => { void appStore.fetchPublicSettings() })
onBeforeUnmount(() => request?.abort())
</script>
