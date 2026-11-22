import { effectScope, nextTick, reactive } from 'vue'
import { flushPromises } from '@vue/test-utils'
import { expect, it, vi } from 'vitest'
import { useAdminUpstreamModels } from '../useAdminUpstreamModels'
import { getUpstreamModels } from '@/api/admin/channels'

const auth = reactive({ isAdmin: false })
vi.mock('@/stores/auth', () => ({ useAuthStore: () => auth }))
vi.mock('@/api/admin/channels', () => ({ getUpstreamModels: vi.fn() }))

it('only fetches for admins, merges distinct IDs across selected groups, and discards them on logout', async () => {
  vi.mocked(getUpstreamModels).mockResolvedValue({
    1: { openai: { alias: ['T1', 'T2'] } },
    2: { openai: { alias: ['T1'] } },
    3: { openai: { alias: ['other'] } }
  })
  const scope = effectScope()
  const lookup = scope.run(() => useAdminUpstreamModels(() => true))!
  expect(getUpstreamModels).not.toHaveBeenCalled()
  auth.isAdmin = true
  await flushPromises()
  expect(lookup([1, 2], 'openai', 'alias')).toEqual(['T1', 'T2'])
  expect(lookup([2], 'openai', 'alias')).toEqual(['T1'])
  auth.isAdmin = false
  expect(lookup([1], 'openai', 'alias')).toEqual([])
  await nextTick()
  expect(vi.mocked(getUpstreamModels).mock.calls[0][0].aborted).toBe(true)
  scope.stop()
})
