import { flushPromises, mount } from '@vue/test-utils'
import { beforeEach, describe, expect, it, vi } from 'vitest'
import { useRoute } from 'vue-router'
import TeamWorkspaceView from '../TeamWorkspaceView.vue'

vi.mock('vue-i18n', async original => ({ ...await original<typeof import('vue-i18n')>(), useI18n: () => ({ t: (key: string) => key }) }))
const api = vi.hoisted(() => ({
  getTeamDetail: vi.fn(), listWalletLedger: vi.fn(), withdrawFromTeam: vi.fn(), listMembers: vi.fn(),
  listTeamInvitations: vi.fn(), updateMember: vi.fn(), createInvitation: vi.fn(), listTeamAPIKeys: vi.fn(),
  createTeamAPIKey: vi.fn(), updateTeamAPIKey: vi.fn(), getTeamUsage: vi.fn(), getTeamUsageSummary: vi.fn(),
}))
vi.mock('@/api/teams', () => ({ teamsAPI: api }))
vi.mock('@/api/groups', () => ({ userGroupsAPI: { getAvailable: async () => [
  { id: 5, name: 'Standard', status: 'active', subscription_type: 'standard' }, { id: 6, name: 'Subscription', subscription_type: 'subscription' },
] } }))
vi.mock('@/stores/auth', () => ({ useAuthStore: () => ({ user: { id: 1 }, refreshUser: vi.fn() }) }))
vi.mock('@/stores/app', () => ({ useAppStore: () => ({}) }))
vi.mock('vue-router', async () => {
  const { reactive } = await import('vue')
  const route = reactive({ params: { id: '7', section: '' } })
  return { useRoute: () => route, useRouter: () => ({ push: (path: string) => { route.params.section = path.split('/')[3] || '' } }) }
})

async function openWorkspace(section = '') {
  Object.assign(useRoute().params, { id: '7', section })
  const wrapper = mount(TeamWorkspaceView, { global: { stubs: {
    AppLayout: { template: '<div><slot /></div>' }, RouterLink: true, Teleport: true, TeamNavigation: true, TotpStepUpDialog: true,
  } } })
  await flushPromises()
  async function click(label: string) {
    const button = wrapper.findAll('button').find(b => b.text() === label)
    expect(button, label).toBeDefined()
    await button!.trigger('click')
    await flushPromises()
  }
  async function submit() {
    await wrapper.get('[role="dialog"] form').trigger('submit')
    await flushPromises()
  }
  return { wrapper, click, submit }
}

beforeEach(() => {
  vi.resetAllMocks()
  api.getTeamDetail.mockImplementation(async id => ({ id, name: `Team ${id}`, status: 'active', my_status: 'active', my_role: 'owner', balance: 42, member_count: 2 }))
})

it('submits the owner withdrawal with in-body TOTP and keeps its reference after an ambiguous error', async () => {
  api.listWalletLedger.mockResolvedValue({ items: [], total: 0 })
  api.withdrawFromTeam.mockRejectedValue(new Error('Network failed'))
  const { wrapper, click, submit } = await openWorkspace()
  await click('teams.tabs.billing')
  await click('teams.billing.withdrawAction')
  await wrapper.get('input[type="number"]').setValue('5')
  await wrapper.get('select').setValue('totp')
  await wrapper.get('input[autocomplete="one-time-code"]').setValue('123456')
  await submit()
  const first = api.withdrawFromTeam.mock.calls[0][1]
  expect(first).toMatchObject({ amount: 5, verification: { method: 'totp', totp_code: '123456' }, ref_id: expect.any(String) })
  await wrapper.get('input[autocomplete="one-time-code"]').setValue('654321')
  await submit()
  expect(api.withdrawFromTeam.mock.calls[1][1].ref_id).toBe(first.ref_id)
  wrapper.unmount()
})

describe('workspace scope and actions', () => {
  it('edits a member quota and creates a link invitation from the members tab', async () => {
    api.listMembers.mockResolvedValue([{ id: 10, team_id: 7, user_id: 2, username: 'Member Two', role: 'member', status: 'active', quota_limit: 3 }])
    api.listTeamInvitations.mockResolvedValue({ items: [], total: 0 })
    api.createInvitation.mockResolvedValue({ token: 'one-time' })
    const { wrapper, click, submit } = await openWorkspace()
    await click('teams.tabs.members')
    await click('common.edit')
    await wrapper.get('input[type="number"]').setValue('20')
    await submit()
    expect(api.updateMember).toHaveBeenCalledWith(7, 2, { role: 'member', quota_limit: 20, status: 'active' })
    await click('teams.invitations.createAction')
    await submit()
    expect(api.createInvitation).toHaveBeenCalledWith(7, expect.objectContaining({ invite_type: 'link', role: 'member', max_uses: 1 }))
    expect(wrapper.get('input[readonly]').element.getAttribute('value')).toBe(`${window.location.origin}/teams/invite/one-time`)
    wrapper.unmount()
  })

  it('creates a team key, rotates only the creator’s key and drops a secret received after changing teams', async () => {
    const key = { id: 4, user_id: 1, name: 'Own key', group_id: 5, key_prefix: 'prefix', quota: 0, status: 'active' }
    api.listTeamAPIKeys.mockImplementation(async id => ({ items: id === 7 ? [key, { ...key, id: 9, name: 'Other key', user_id: 2 }] : [], total: 2 }))
    api.createTeamAPIKey.mockResolvedValue({ ...key, key: 'one-time-key' })
    let finish!: (value: unknown) => void
    api.updateTeamAPIKey.mockImplementation(() => new Promise(resolve => { finish = resolve }))
    const { wrapper, click, submit } = await openWorkspace('keys')
    expect(api.listTeamAPIKeys).toHaveBeenCalledWith(7, { page: 1, page_size: 20 })
    const other = wrapper.findAll('tr').find(row => row.text().includes('Other key'))
    expect(other).toBeDefined()
    expect(other!.text()).not.toContain('teams.keys.regenerateAction')
    await click('teams.keys.createAction')
    const dialog = wrapper.get('[role="dialog"]')
    expect(dialog.text()).not.toContain('Subscription')
    await dialog.get('input[maxlength="100"]').setValue('My key')
    await dialog.get('select').setValue('5')
    await dialog.get('input[type="password"]').setValue('test-password')
    await submit()
    expect(api.createTeamAPIKey).toHaveBeenCalledWith(7, { name: 'My key', group_id: 5, quota: 0, verification: { method: 'password', password: 'test-password' } })
    expect(wrapper.get('input[readonly]').element.getAttribute('value')).toBe('one-time-key')
    await wrapper.get('[role="dialog"] [aria-label="Close modal"]').trigger('click')
    await click('teams.keys.regenerateAction')
    await wrapper.get('input[type="password"]').setValue('test-password')
    await submit()
    expect(api.updateTeamAPIKey).toHaveBeenCalledWith(7, 4, { regenerate_key: true, verification: { method: 'password', password: 'test-password' } })
    useRoute().params.id = '8'
    await flushPromises()
    finish({ ...key, key: 'stale-key' })
    await flushPromises()
    expect(wrapper.text()).toContain('Team 8')
    expect(wrapper.text()).not.toContain('Own key')
    expect(wrapper.find('input[readonly]').exists()).toBe(false)
    wrapper.unmount()
  })

  it('keeps new-team usage and summary when an earlier team responds last', async () => {
    let finish!: (value: unknown) => void
    api.getTeamUsage.mockImplementationOnce(() => new Promise(resolve => { finish = resolve })).mockResolvedValue({ items: [{ id: 8, model: 'Current model', actual_cost: 3 }], total: 1 })
    api.getTeamUsageSummary.mockImplementation(async id => ({ requests: id, actual_cost: id, members: [] }))
    const { wrapper } = await openWorkspace('usage')
    useRoute().params.id = '8'
    await flushPromises()
    finish({ items: [{ id: 7, model: 'Old model' }], total: 1 })
    await flushPromises()
    expect(wrapper.text()).toContain('Current model')
    expect(wrapper.text()).not.toContain('Old model')
    expect(api.getTeamUsageSummary).toHaveBeenLastCalledWith(8, expect.any(Object))
    wrapper.unmount()
  })
})
