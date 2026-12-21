import { afterEach, beforeEach, expect, it, vi } from 'vitest'
import { reactive } from 'vue'
import { enableAutoUnmount, flushPromises, mount } from '@vue/test-utils'
import { createI18n } from 'vue-i18n'
import common from '@/i18n/locales/zh/common'
import dashboard from '@/i18n/locales/zh/dashboard'
import ModelPlazaView from '../ModelPlazaView.vue'

vi.hoisted(() => { vi.stubGlobal('__INTLIFY_JIT_COMPILATION__', true) })

const get = vi.fn()
const auth = reactive({ isAuthenticated: true, user: { id: 1 }, isAdmin: false })
const route = { query: { embedded: '0' } }
vi.mock('@/api/client', () => ({ apiClient: { get: (...args: unknown[]) => get(...args) } }))
vi.mock('@/stores/auth', () => ({ useAuthStore: () => auth }))
vi.mock('@/stores/app', () => ({ useAppStore: () => ({ fetchPublicSettings: vi.fn() }) }))
vi.mock('vue-router', () => ({ useRoute: () => route }))

enableAutoUnmount(afterEach)
beforeEach(() => {
  get.mockReset()
  auth.isAuthenticated = true
  auth.user.id = 1
  auth.isAdmin = false
})

const teams = [{ id: 7, name: 'Orchard' }, { id: 8, name: 'Forest' }]
const model = {
  name: 'gpt-4.1', platform: 'openai', official_pricing: null,
  pricing: { billing_mode: 'token', input_price: 3e-6, output_price: 15e-6, intervals: [] }
}
const standard = {
  id: 1, name: 'Standard', platform: 'openai', subscription_type: 'standard',
  rate_multiplier: 2, models: [model]
}
const subscription = {
  ...standard, id: 2, name: 'Subscriber', subscription_type: 'subscription',
  rate_multiplier: 1, user_rate_multiplier: 0.5
}
const personal = { data: { description: '', groups: [standard] } }
const team = {
  data: {
    description: '', pricing_teams: teams, pricing_team_id: 8,
    groups: [{ ...standard, user_rate_multiplier: 10 }, subscription]
  }
}

async function render(embedded = false) {
  route.query.embedded = embedded ? '1' : '0'
  const wrapper = mount(ModelPlazaView, {
    global: {
      plugins: [createI18n({ legacy: false, locale: 'zh', messages: { zh: { ...common, ...dashboard } } })],
      stubs: {
        AppLayout: { template: '<main><slot /></main>' }, PlazaNavBar: true,
        Icon: true, PlatformIcon: true
      }
    }
  })
  await flushPromises()
  return wrapper
}

function expectDefaultRequests(count: number) {
  expect(get).toHaveBeenCalledTimes(count)
  for (const [url, config] of get.mock.calls) {
    expect(url).toBe('/model-plaza')
    expect(config.params?.team_id).toBeUndefined()
  }
}

it.each([true, false])('shows a single team’s rates without a payment selector or hint (embedded=%s)', async embedded => {
  get.mockResolvedValueOnce({ data: { ...team.data, pricing_teams: [teams[1]] } })
  const wrapper = await render(embedded)
  expectDefaultRequests(1)
  expect(wrapper.find('h1').exists()).toBe(!embedded)
  expect(wrapper.find('select').exists()).toBe(false)
  expect(wrapper.text()).not.toContain('Forest')
  expect(wrapper.text()).toContain('10x')
})

it('identifies only the server-selected team in a read-only note for multiple teams', async () => {
  get.mockResolvedValueOnce(team)
  const wrapper = await render()
  expect(wrapper.text()).toContain('标准分组按团队「Forest」的倍率显示')
  expect(wrapper.text()).not.toContain('Orchard')
  expect(wrapper.find('select').exists()).toBe(false)
  expectDefaultRequests(1)
})

it('retains personal subscription prices and filters standard groups by the absolute override', async () => {
  get.mockResolvedValueOnce(team)
  const wrapper = await render()
  const sections = wrapper.findAll('section')
  expect(sections).toHaveLength(2)
  expect(sections[0].get('header').text()).toContain('订阅')
  expect(sections[0].get('header').text()).toContain('0.5x')
  expect(sections[0].get('tbody td:nth-child(3)').text()).toBe('$1.50')
  await wrapper.findAll('button').find(b => b.text() === '10x')!.trigger('click')
  expect(wrapper.findAll('section')).toHaveLength(1)
  expect(wrapper.get('section header').text()).toContain('10x')
  expect(wrapper.get('tbody td:last-child').text()).toContain('10x')
  expect(wrapper.get('tbody td:nth-child(3)').text()).toBe('$30.00')
  expect(wrapper.get('tbody td:nth-child(4)').text()).toBe('$150.00')
  expectDefaultRequests(1)
})

it('uses a final per-model quote of 10x once even when the group defaults to 0.151x', async () => {
  const group = {
    ...standard, rate_multiplier: 0.151, user_rate_multiplier: 10,
    models: [{ ...model, rate_multiplier: 10 }]
  }
  get.mockResolvedValueOnce({ data: { ...team.data, groups: [group] } })
  const wrapper = await render()
  expect(wrapper.get('section header').text()).toContain('10x')
  expect(wrapper.get('tbody td:last-child').text()).toBe('10x')
  expect(wrapper.get('tbody td:nth-child(3)').text()).toBe('$30.00')
})

it('reloads on login and logout, clearing filters, team name and subscriber prices', async () => {
  auth.isAuthenticated = false
  get.mockResolvedValueOnce(personal).mockResolvedValueOnce(team).mockResolvedValueOnce(personal)
  const wrapper = await render(true)
  expect(wrapper.get('h1').text()).toBe('模型广场')
  expect(wrapper.text()).toContain('登录后')
  auth.isAuthenticated = true
  await flushPromises()
  expect(wrapper.find('h1').exists()).toBe(false)
  expect(wrapper.text()).toContain('Forest')
  await wrapper.findAll('button').find(b => b.text() === 'Subscriber')!.trigger('click')
  await wrapper.get('input').setValue('gpt')
  expect(wrapper.findAll('section')).toHaveLength(1)
  auth.isAuthenticated = false
  await flushPromises()
  expect(wrapper.get('input').element.value).toBe('')
  expect(wrapper.text()).not.toContain('Forest')
  expect(wrapper.text()).not.toContain('Subscriber')
  expect(wrapper.get('section header').text()).toContain('2x')
  expectDefaultRequests(3)
})

it('cancels the previous account request and ignores its late response', async () => {
  let resolve!: (value: typeof team) => void
  get.mockImplementationOnce(() => new Promise(done => { resolve = done })).mockResolvedValueOnce(personal)
  const wrapper = await render()
  const signal = get.mock.calls[0][1].signal
  expect(wrapper.find('[role="status"]').exists()).toBe(true)
  auth.user.id = 2
  await flushPromises()
  expect(signal.aborted).toBe(true)
  resolve(team)
  await flushPromises()
  expect(wrapper.text()).not.toContain('Forest')
  expect(wrapper.get('section header').text()).toContain('2x')
  expectDefaultRequests(2)
})

it('clears the last quote on account change and retries without specifying a team', async () => {
  get.mockResolvedValueOnce(team).mockRejectedValueOnce(new Error()).mockResolvedValueOnce(personal)
  const wrapper = await render()
  await wrapper.get('input').setValue('old search')
  auth.user.id = 2
  await flushPromises()
  expect(wrapper.find('section').exists()).toBe(false)
  expect(wrapper.text()).not.toContain('Forest')
  await wrapper.get('[role="alert"] button').trigger('click')
  await flushPromises()
  expect(wrapper.get('input').element.value).toBe('')
  expect(wrapper.get('section header').text()).toContain('2x')
  expectDefaultRequests(3)
})

it('keeps upstream model details available to administrators with team pricing', async () => {
  auth.isAdmin = true
  get.mockResolvedValueOnce(team).mockResolvedValueOnce({
    data: { 1: { openai: { 'gpt-4.1': ['upstream-gpt'] } } }
  })
  const wrapper = await render(true)
  expect(wrapper.text()).toContain('上游模型：upstream-gpt')
  expect(wrapper.text()).toContain('订阅')
})
