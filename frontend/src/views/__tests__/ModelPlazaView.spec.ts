import { afterEach, beforeEach, expect, it, vi } from 'vitest'
import { reactive } from 'vue'
import { enableAutoUnmount, flushPromises, mount } from '@vue/test-utils'
import ModelPlazaView from '../ModelPlazaView.vue'

const get = vi.fn()
const auth = reactive({ isAuthenticated: true, user: { id: 1 }, isAdmin: false })
const route = { query: { embedded: '0' } }
vi.mock('@/api/client', () => ({ apiClient: { get: (...args: unknown[]) => get(...args) } }))
vi.mock('@/stores/auth', () => ({ useAuthStore: () => auth }))
vi.mock('@/stores/app', () => ({ useAppStore: () => ({ fetchPublicSettings: vi.fn() }) }))
vi.mock('vue-router', () => ({ useRoute: () => route }))
vi.mock('vue-i18n', async importOriginal => ({
  ...await importOriginal<typeof import('vue-i18n')>(),
  useI18n: () => ({ t: (key: string, params?: { name: string }) => params?.name ?? key })
}))

enableAutoUnmount(afterEach)
beforeEach(() => {
  get.mockReset()
  auth.isAuthenticated = true
  auth.user.id = 1
})

const teams = [{ id: 7, name: 'Orchard' }, { id: 8, name: 'Forest' }]
function quote(id?: number, options = teams) {
  const group = { id: id ?? 1, name: id ? 'Team group' : 'Personal group', platform: 'openai',
    subscription_type: 'standard', rate_multiplier: id ? 0.5 : 1, models: [] }
  return { data: { description: '', groups: [group], pricing_teams: options, pricing_team_id: id } }
}

async function render(embedded = false) {
  route.query.embedded = embedded ? '1' : '0'
  const wrapper = mount(ModelPlazaView, {
    global: { stubs: {
      AppLayout: { template: '<main><slot /></main>' }, PlazaNavBar: true,
      Icon: true, PlatformIcon: true, GroupBadge: true
    } }
  })
  await flushPromises()
  return wrapper
}

it.each([true, false])('shows the server default and requests personal pricing explicitly (embedded=%s)', async embedded => {
  get.mockResolvedValueOnce(quote(7, teams.slice(0, 1))).mockResolvedValueOnce(quote())
  const wrapper = await render(embedded)
  expect(get).toHaveBeenCalledTimes(1)
  expect(get.mock.calls[0][0]).toBe('/model-plaza')
  expect(get.mock.calls[0][1].params?.team_id).toBeUndefined()
  const select = wrapper.get('select')
  expect(select.element.value).toBe('7')
  expect(select.text()).toContain('Orchard')
  expect(wrapper.text()).toContain('0.5x')
  await select.setValue('0')
  await flushPromises()
  expect(get.mock.calls[1][1].params).toEqual({ team_id: 0 })
  expect(select.element.value).toBe('0')
  expect(wrapper.text()).toContain('Personal group')
})

it('clears old filters and only offers standard groups for team prices', async () => {
  const team = quote(8)
  team.data.groups.push({ ...team.data.groups[0], id: 9, name: 'Subscriber', subscription_type: 'subscription' })
  get.mockResolvedValueOnce(quote()).mockResolvedValueOnce(team)
  const wrapper = await render()
  expect(wrapper.get('select').element.value).toBe('0')
  await wrapper.findAll('button').find(b => b.text() === 'Personal group')!.trigger('click')
  await wrapper.get('input').setValue('personal model')
  await wrapper.get('select').setValue('8')
  await flushPromises()
  expect(get.mock.calls[1][1].params).toEqual({ team_id: 8 })
  expect(wrapper.get('input').element.value).toBe('')
  expect(wrapper.findAll('section')).toHaveLength(1)
  expect(wrapper.text()).not.toContain('Subscriber')
})

it('keeps a failed selection for retry and labels a personal response as personal', async () => {
  get.mockResolvedValueOnce(quote()).mockRejectedValueOnce(new Error()).mockResolvedValueOnce(quote())
  const wrapper = await render()
  await wrapper.get('select').setValue('7')
  await flushPromises()
  expect(wrapper.find('section').exists()).toBe(false)
  expect(wrapper.get('select').element.value).toBe('7')
  await wrapper.get('[role="alert"] button').trigger('click')
  await flushPromises()
  expect(get.mock.calls[2][1].params).toEqual({ team_id: 7 })
  expect(wrapper.get('select').element.value).toBe('0')
  expect(wrapper.text()).toContain('Personal group')
})

it('ignores late replies after a scope change or an account change', async () => {
  let resolve!: (value: ReturnType<typeof quote>) => void
  get.mockResolvedValueOnce(quote()).mockImplementationOnce(() => new Promise(done => { resolve = done }))
    .mockResolvedValueOnce(quote(8))
  const wrapper = await render()
  await wrapper.get('select').setValue('7')
  expect(wrapper.text()).not.toContain('Personal group')
  await wrapper.get('select').setValue('8')
  await flushPromises()
  resolve(quote(7))
  await flushPromises()
  expect(wrapper.get('select').element.value).toBe('8')

  get.mockImplementationOnce(() => new Promise(done => { resolve = done })).mockResolvedValueOnce(quote(undefined, []))
  await wrapper.get('select').setValue('7')
  auth.user.id = 2
  await flushPromises()
  resolve(quote(7))
  await flushPromises()
  expect(get.mock.calls[4][1].params?.team_id).toBeUndefined()
  expect(wrapper.find('select').exists()).toBe(false)
  expect(wrapper.text()).not.toContain('Orchard')
  expect(wrapper.text()).toContain('Personal group')
})
