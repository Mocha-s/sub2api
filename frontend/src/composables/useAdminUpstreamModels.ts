import { shallowRef, watch } from 'vue'
import { getUpstreamModels, type GroupUpstreamModels } from '@/api/admin/channels'
import { useAuthStore } from '@/stores/auth'

export function useAdminUpstreamModels(source: () => unknown) {
  const auth = useAuthStore()
  const catalog = shallowRef<GroupUpstreamModels>({})
  watch(() => auth.isAdmin && source(), async (active, _, onCleanup) => {
    catalog.value = {}
    if (!active) return
    const ctrl = new AbortController()
    onCleanup(() => ctrl.abort())
    try {
      const data = await getUpstreamModels(ctrl.signal)
      if (!ctrl.signal.aborted) catalog.value = data
    } catch (error) {
      if (!ctrl.signal.aborted) console.error('Failed to load upstream model IDs', error)
    }
  }, { immediate: true })

  return (groups: number[], platform: string, model: string): string[] => {
    if (!auth.isAdmin) return []
    const ids = groups.flatMap(gid => {
      const values = catalog.value[gid]?.[platform]?.[model]
      return Array.isArray(values) ? values : []
    })
    const distinct = [...new Set(ids)].sort()
    return distinct.length === 1 && distinct[0] === model ? [] : distinct
  }
}
