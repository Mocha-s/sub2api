import { flushPromises, mount } from '@vue/test-utils'
import { describe, expect, it, vi } from 'vitest'

vi.mock('vue-i18n', async (original) => ({ ...await original<typeof import('vue-i18n')>(), useI18n: () => ({ t: (key: string) => key }) }))

const deps = vi.hoisted(() => ({ list: vi.fn(), adjust: vi.fn(), run: vi.fn((action: () => unknown) => action()) }))
vi.mock('@/api/admin/teams', () => ({ adminTeamsAPI: { list: deps.list, adjustBalance: deps.adjust } }))
vi.mock('@/composables/useStepUp', () => ({ useStepUp: () => ({ run: deps.run, onCancel: vi.fn() }), isStepUpCancelled: () => false }))
vi.mock('@/stores/app', () => ({ useAppStore: () => ({ showSuccess: vi.fn(), showError: vi.fn() }) }))
vi.mock('vue-router', () => ({ useRoute: () => ({ query: {} }) }))

describe('admin team balance', () => {
  it('wraps a signed adjustment in step-up and preserves its reference on retry', async () => {
    deps.list.mockResolvedValue({ items: [{ id: 7, name: 'Team Seven', status: 'active', balance: 42 }], total: 1 })
    deps.adjust.mockRejectedValueOnce(new Error('Network failed')).mockResolvedValue({ team_balance: 37 })
    const { default: View } = await import('../TeamsView.vue')
    const wrapper = mount(View, { global: {
      stubs: { AppLayout: { template: '<div><slot /></div>' }, TotpStepUpDialog: true, Teleport: true },
    } })
    await flushPromises()
    const adjust = wrapper.findAll('button').find((b) => b.text() === 'admin.teams.actions.adjustBalance')
    expect(adjust).toBeDefined()
    await adjust!.trigger('click')
    await wrapper.get('[role="dialog"] input[type="number"]').setValue('-5')
    await wrapper.get('[role="dialog"] form').trigger('submit')
    await flushPromises()
    const first = deps.adjust.mock.calls[0][1]
    expect(first).toMatchObject({ amount: -5, ref_id: expect.any(String) })
    expect(deps.run).toHaveBeenCalledTimes(2)
    await wrapper.get('[role="dialog"] form').trigger('submit')
    await flushPromises()
    expect(deps.adjust).toHaveBeenLastCalledWith(7, first)
    wrapper.unmount()
  })
})
