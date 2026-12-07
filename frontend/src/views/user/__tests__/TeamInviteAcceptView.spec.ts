import { flushPromises, mount } from '@vue/test-utils'
import { describe, expect, it, vi } from 'vitest'

vi.mock('vue-i18n', async (original) => ({ ...await original<typeof import('vue-i18n')>(), useI18n: () => ({ t: (key: string) => key }) }))

const deps = vi.hoisted(() => ({
  preview: vi.fn(), accept: vi.fn(), push: vi.fn(), auth: { isAuthenticated: false },
}))
vi.mock('@/api/teams', () => ({ teamsAPI: { getInvitationPreview: deps.preview, acceptInvitationByToken: deps.accept } }))
vi.mock('@/stores/auth', () => ({ useAuthStore: () => deps.auth }))
vi.mock('@/stores/app', () => ({ useAppStore: () => ({}) }))
vi.mock('vue-router', () => ({
  useRoute: () => ({ params: { token: 'test-token' }, fullPath: '/teams/invite/test-token' }),
  useRouter: () => ({ push: deps.push }),
}))

describe('team link invitation', () => {
  it('lets an authenticated invitee accept a valid preview and opens the returned team', async () => {
    deps.auth.isAuthenticated = true
    deps.preview.mockResolvedValue({ team_id: 7, team_name: 'Dev', valid: true, role: 'member' })
    deps.accept.mockResolvedValue({ team_id: 7 })
    const { default: View } = await import('../TeamInviteAcceptView.vue')
    const wrapper = mount(View, { global: {
      stubs: { AppLayout: { template: '<div><slot /></div>' }, AuthLayout: true, RouterLink: true },
    } })
    await flushPromises()
    expect(wrapper.text()).toContain('Dev')
    await wrapper.get('button').trigger('click')
    await flushPromises()
    expect(deps.accept).toHaveBeenCalledWith('test-token')
    expect(deps.push).toHaveBeenCalledWith('/teams/7')
    wrapper.unmount()
  })
})
