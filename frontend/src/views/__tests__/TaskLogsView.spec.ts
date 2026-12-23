import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { flushPromises, mount } from '@vue/test-utils'
import type { VueWrapper } from '@vue/test-utils'
import TaskLogsView from '../TaskLogsView.vue'
import Select from '@/components/common/Select.vue'
import type { TaskLog } from '@/api/taskLogs'

const { get, showError, showSuccess, saveAs, copyToClipboard } = vi.hoisted(() => ({ get: vi.fn(), showError: vi.fn(), showSuccess: vi.fn(), saveAs: vi.fn(), copyToClipboard: vi.fn() }))
vi.mock('@/api/client', () => ({ apiClient: { get } }))
vi.mock('@/stores/app', () => ({ useAppStore: () => ({ showError, showSuccess }) }))
vi.mock('@/composables/useClipboard', () => ({ useClipboard: () => ({ copyToClipboard }) }))
vi.mock('file-saver', () => ({ saveAs }))
vi.mock('vue-i18n', async importOriginal => ({
  ...await importOriginal<typeof import('vue-i18n')>(),
  useI18n: () => ({ t: (key: string) => key })
}))

const task = (overrides: Partial<TaskLog> = {}): TaskLog => ({
  type: 'video', task_id: 'task_1', platform: 'openai', model: 'sora-2',
  status: 'succeeded', raw_status: 'completed', progress: 100,
  submitted_at: '2026-11-13T00:00:00Z', finished_at: '2026-11-13T00:01:23Z',
  cost_usd: 0.8, prompt: 'draw a cat', has_result: true, ...overrides
})
const page = (rows: TaskLog[]) => ({ data: { items: rows, total: rows.length, page: 1, page_size: 20, pages: 1 } })
let wrapper: VueWrapper | undefined
function render(admin = false, realSelect = false) {
  wrapper = mount(TaskLogsView, {
    props: { admin },
    global: { stubs: {
      AppLayout: { template: '<main><slot /></main>' },
      TablePageLayout: { template: '<div><slot name="filters" /><slot name="table" /><slot name="pagination" /></div>' },
      BaseDialog: { props: ['show', 'title'], template: '<section v-if="show" role="dialog"><h2>{{ title }}</h2><slot /><slot name="footer" /></section>' },
      DateRangePicker: true, Select: !realSelect, Pagination: true, VideoSettlementModal: true,
      teleport: true, transition: false
    } }
  })
  return wrapper
}
function button(key: string) {
  const found = wrapper!.findAll('button').find(node => node.text() === key)
  expect(found, `button ${key}`).toBeDefined()
  return found!
}
function deferred<T>() {
  let resolve!: (value: T) => void
  const promise = new Promise<T>(res => { resolve = res })
  return { promise, resolve }
}

beforeEach(() => {
  vi.resetAllMocks()
  copyToClipboard.mockReset()
  vi.useFakeTimers()
  vi.spyOn(document, 'hidden', 'get').mockReturnValue(false)
  Object.defineProperty(URL, 'createObjectURL', { configurable: true, value: vi.fn(() => 'blob:preview') })
  Object.defineProperty(URL, 'revokeObjectURL', { configurable: true, value: vi.fn() })
})
afterEach(() => {
  wrapper?.unmount()
  wrapper = undefined
  vi.useRealTimers()
  vi.restoreAllMocks()
})

describe('task log user filter', () => {
  it('searches users by email, filters by the selection and clears it', async () => {
    get.mockImplementation(async (url: string) => url === '/admin/usage/search-users'
      ? { data: [{ id: 42, email: 'alice@example.com', deleted: false }] }
      : page([]))
    render(true, true)
    await flushPromises()
    expect(wrapper!.find('input[type=number]').exists()).toBe(false)
    await wrapper!.get('button[aria-label="admin.usage.userFilter"]').trigger('click')
    const search = wrapper!.get('input[placeholder="admin.usage.searchUserPlaceholder"]')
    await search.setValue('alice')
    await vi.advanceTimersByTimeAsync(300)
    expect(get).toHaveBeenCalledWith('/admin/usage/search-users', { params: { q: 'alice' } })
    const option = wrapper!.get('[role=option]')
    expect(option.text()).toBe('alice@example.com')
    await option.trigger('click')
    await flushPromises()
    expect(wrapper!.get('button[aria-label="admin.usage.userFilter"]').text()).toContain('alice@example.com')
    expect(get).toHaveBeenLastCalledWith('/admin/task-logs', expect.objectContaining({
      params: expect.objectContaining({ user_id: 42, page: 1 })
    }))
    await wrapper!.get('[aria-label="Clear selection"]').trigger('click')
    await flushPromises()
    expect(get).toHaveBeenLastCalledWith('/admin/task-logs', expect.objectContaining({
      params: expect.objectContaining({ user_id: undefined, page: 1 })
    }))
  })

  it('does not expose user search on the user page', async () => {
    get.mockResolvedValue(page([]))
    render()
    await flushPromises()
    expect(wrapper!.findComponent('[aria-label="admin.usage.userFilter"]').exists()).toBe(false)
    expect(wrapper!.findAllComponents(Select)).toHaveLength(2)
  })

  it('ignores stale search responses and handles failed searches', async () => {
    const pending = deferred<{ data: { id: number; email: string; deleted: boolean }[] }>()
    get.mockImplementation(async (url: string, config: { params: { q?: string } }) => {
      if (url !== '/admin/usage/search-users') return page([])
      if (config.params.q === 'old') return pending.promise
      if (config.params.q === 'error') throw new Error('Search unavailable')
      return { data: [{ id: 42, email: 'alice@example.com', deleted: false }] }
    })
    render(true, true)
    await flushPromises()
    await wrapper!.get('button[aria-label="admin.usage.userFilter"]').trigger('click')
    const search = wrapper!.get('input[placeholder="admin.usage.searchUserPlaceholder"]')
    await search.setValue('old')
    await vi.advanceTimersByTimeAsync(300)
    await search.setValue('alice')
    await vi.advanceTimersByTimeAsync(300)
    pending.resolve({ data: [{ id: 1, email: 'old@example.com', deleted: false }] })
    await flushPromises()
    expect(wrapper!.get('[role=option]').text()).toBe('alice@example.com')
    await search.setValue('error')
    await vi.advanceTimersByTimeAsync(300)
    expect(wrapper!.find('[role=option]').exists()).toBe(false)
    expect(wrapper!.text()).not.toContain('common.loading')
  })
})

describe('task details and diagnostics', () => {
  it.each([false, true])('shows the failure reason in the status column without querying diagnostics (admin=%s)', async admin => {
    const reason = '输入内容未通过审核，请调整提示词或参考素材。'
    get.mockResolvedValueOnce(page([task({ status: 'failed', raw_status: 'failed', has_result: false, error_message: reason })]))
    render(admin)
    await flushPromises()
    expect(wrapper!.get('.task-list .state').text()).toContain(reason)
    expect(get).toHaveBeenCalledTimes(1)
  })

  it('loads only the encoded detail path and preserves the row, zero values and final bill', async () => {
    get.mockResolvedValueOnce(page([task({
      task_id: 't/a #', status: 'failed', raw_status: 'failed', has_result: false, error_message: 'Timeout'
    })])).mockResolvedValueOnce({ data: {
      task_id: 't/a #', request: { aspect_ratio: '16:9', image_count: 0, seconds: 8 },
      billing: { billing_mode: 'video', initial_cost_usd: 0.8, final_cost_usd: 0, rate_multiplier: 0 }
    } })
    render(true)
    await flushPromises()
    expect(get).toHaveBeenCalledTimes(1)
    await button('taskLogs.view').trigger('click')
    await flushPromises()
    expect(get).toHaveBeenCalledTimes(2)
    expect(get).toHaveBeenLastCalledWith('/admin/task-logs/video/t%2Fa%20%23/detail', expect.anything())
    const dialog = wrapper!.get('[role=dialog]').text()
    for (const value of ['draw a cat', 'Timeout', '16:9', 'taskLogs.noReferences', '$0.8000', '$0.0000', '0×']) {
      expect(dialog).toContain(value)
    }
    expect(dialog).not.toContain('taskLogs.requestBody')
    expect(dialog).not.toContain('taskLogs.videoCount')
  })

  it('keeps task-row details and retries when the billing request fails', async () => {
    get.mockResolvedValueOnce(page([task({ status: 'failed', has_result: false })]))
      .mockRejectedValueOnce(new Error('detail unavailable'))
      .mockResolvedValueOnce({ data: { task_id: 'task_1', request: { image_count: 0 }, billing: { final_cost_usd: 0 } } })
    render(true)
    await flushPromises()
    await button('taskLogs.view').trigger('click')
    await flushPromises()
    expect(wrapper!.get('[role=alert]').text()).toContain('taskLogs.detailFailed')
    expect(wrapper!.get('[role=dialog]').text()).toContain('draw a cat')
    await button('common.tryAgain').trigger('click')
    await flushPromises()
    expect(wrapper!.get('[role=dialog]').text()).toContain('taskLogs.noReferences')
    expect(wrapper!.get('[role=dialog]').text()).toContain('$0.0000')
  })

  it('ignores a late billing response after switching between tasks', async () => {
    const pending = deferred<{ data: { task_id: string; request: Record<string, unknown>; billing: Record<string, unknown> } }>()
    get.mockResolvedValueOnce(page([task(), task({ task_id: 'task_2', model: 'veo-3' })]))
      .mockReturnValueOnce(pending.promise)
      .mockResolvedValueOnce({ data: { task_id: 'task_2', request: {}, billing: { final_cost_usd: 0.25 } } })
    render()
    await flushPromises()
    const views = wrapper!.findAll('button').filter(node => node.text() === 'taskLogs.view')
    await views[0].trigger('click')
    await views[1].trigger('click')
    await flushPromises()
    pending.resolve({ data: { task_id: 'task_1', request: { resolution: 'stale' }, billing: { final_cost_usd: 7 } } })
    await flushPromises()
    const dialog = wrapper!.get('[role=dialog]')
    expect(dialog.text()).toContain('veo-3')
    expect(dialog.text()).toContain('$0.2500')
    expect(dialog.text()).not.toContain('stale')
    expect(dialog.text()).not.toContain('$7.0000')
  })

  it.each(['batch_image', 'video'] as const)('copies IDs and shows only existing fields for batch and canvas rows (%s)', async type => {
    const id = type === 'video' ? 'task_canvas_123' : 'batch_1'
    get.mockResolvedValueOnce(page([task({ type, task_id: id, cost_known: false, cost_usd: 0 })]))
    render(true)
    await flushPromises()
    await button(id).trigger('click')
    expect(copyToClipboard).toHaveBeenCalledWith(id)
    await button('taskLogs.view').trigger('click')
    await flushPromises()
    expect(get).toHaveBeenCalledTimes(1)
    expect(wrapper!.get('[role=dialog]').text()).toContain('draw a cat')
    expect(wrapper!.get('[role=dialog]').text()).not.toContain('taskLogs.partialDetail')
    expect(wrapper!.text()).not.toContain('$0.0000')
  })

  it('renders JSON as text, expands long values, copies the full record and switches to diagnostics', async () => {
    const data = {
      task_id: 'task_1', provider_status: 'DONE', request_body: { prompt: '<img src=x>' + 'x'.repeat(350) + 'TAIL' },
      upstream_response_body: { result: 'https://example.com/private.jpg' }
    }
    get.mockResolvedValueOnce(page([task()])).mockResolvedValueOnce({ data })
    render(true)
    await flushPromises()
    await button('task_1').trigger('click')
    await flushPromises()
    const dialog = wrapper!.get('[role=dialog]')
    expect(dialog.find('img, a').exists()).toBe(false)
    expect(dialog.text()).not.toContain('TAIL')
    await button('taskLogs.copyJson').trigger('click')
    expect(JSON.parse(copyToClipboard.mock.calls[0][0])).toEqual(data)
    await button('taskLogs.expand').trigger('click')
    expect(dialog.text()).toContain('TAIL')
    await button('taskLogs.collapse').trigger('click')
    expect(dialog.text()).not.toContain('TAIL')
    await button('taskLogs.diagnostics').trigger('click')
    expect(dialog.text()).toContain('taskLogs.providerStatus')
    expect(dialog.text()).toContain('DONE')
    expect(dialog.text()).toContain('taskLogs.requestBody')
    expect(dialog.text()).toContain('taskLogs.upstreamResponseBody')
    expect(get).toHaveBeenCalledTimes(2)
  })

  it('shows missing or truncated request JSON from the task ID popup and offers recovery', async () => {
    get.mockResolvedValueOnce(page([task({ status: 'failed', has_result: false })]))
      .mockResolvedValueOnce({ data: {
        task_id: 'task_1', status: 'failed', provider_status: 'failed', error_message: '',
        request_body: null, request_body_truncated: true
      } })
    render(true)
    await flushPromises()
    await button('task_1').trigger('click')
    await flushPromises()
    expect(wrapper!.get('[role=dialog]').text()).toContain('taskLogs.requestBodyUnavailable')
    expect(wrapper!.get('[role=dialog]').text()).toContain('taskLogs.requestBodyTruncated')

    await button('common.close').trigger('click')
    get.mockRejectedValueOnce(new Error('Diagnostics unavailable'))
    await button('task_1').trigger('click')
    await flushPromises()
    expect(wrapper!.get('[role=alert]').text()).toContain('Diagnostics unavailable')
    expect(wrapper!.get('[role=alert]').text()).toContain('common.tryAgain')
  })

  it('shows loading while task diagnostics are pending and discards them after closing', async () => {
    const pending = deferred<{ data: { task_id: string; status: string; provider_status: string; error_message: string; request_body: Record<string, unknown>; request_body_truncated: boolean } }>()
    get.mockResolvedValueOnce(page([task({ status: 'failed', has_result: false })])).mockReturnValueOnce(pending.promise)
    render(true)
    await flushPromises()
    await button('task_1').trigger('click')
    expect(wrapper!.get('[role=status]').text()).toContain('taskLogs.loadingJsonLog')
    await button('common.close').trigger('click')
    pending.resolve({ data: {
      task_id: 'task_1', status: 'failed', provider_status: 'failed', error_message: 'STALE RESULT',
      request_body: { prompt: 'stale' }, request_body_truncated: false
    } })
    await flushPromises()
    expect(wrapper!.find('[role=dialog]').exists()).toBe(false)
    expect(wrapper!.text()).not.toContain('STALE RESULT')
  })

  it.each(['video', 'image', 'batch_image'] as const)('keeps %s diagnostics off the user page', async type => {
    get.mockResolvedValueOnce(page([task({ type, status: 'failed', has_result: false })]))
    render()
    await flushPromises()
    await button('task_1').trigger('click')
    expect(copyToClipboard).toHaveBeenCalledWith('task_1')
    expect(wrapper!.find('[role=dialog]').exists()).toBe(false)
    await button('taskLogs.view').trigger('click')
    await flushPromises()
    expect(get).toHaveBeenCalledTimes(type === 'batch_image' ? 1 : 2)
    if (type !== 'batch_image') expect(get).toHaveBeenLastCalledWith(`/task-logs/${type}/task_1/detail`, expect.anything())
    expect(wrapper!.text()).not.toContain('taskLogs.requestBody')
    expect(wrapper!.text()).not.toContain('taskLogs.upstreamResponseBody')
  })

  it('clears administrator diagnostics when switching to the user page', async () => {
    get.mockResolvedValueOnce(page([task({ status: 'failed', has_result: false })]))
      .mockResolvedValueOnce({ data: {
        task_id: 'task_1', upstream_response_body: { id: 'task_provider_video' }
      } })
      .mockResolvedValueOnce(page([task()]))
    render(true)
    await flushPromises()
    await button('task_1').trigger('click')
    await flushPromises()
    expect(wrapper!.get('[role=dialog]').text()).toContain('task_provider_video')
    await wrapper!.setProps({ admin: false })
    await flushPromises()
    expect(wrapper!.find('[role=dialog]').exists()).toBe(false)
    expect(wrapper!.text()).not.toContain('task_provider_video')
    await button('task_1').trigger('click')
    expect(copyToClipboard).toHaveBeenCalledWith('task_1')
    expect(get).toHaveBeenCalledTimes(3)
  })

  it('ignores a late diagnostics response after the administrator changes tasks', async () => {
    const pending = deferred<{ data: { task_id: string; status: string; provider_status: string; error_message: string; request_body: Record<string, unknown>; request_body_truncated: boolean } }>()
    get.mockResolvedValueOnce(page([
      task({ status: 'failed', has_result: false }),
      task({ task_id: 'task_2', status: 'failed', has_result: false })
    ])).mockReturnValueOnce(pending.promise).mockResolvedValueOnce({ data: {
      task_id: 'task_2', status: 'failed', provider_status: 'failed', error_message: 'Task two failed',
      request_body: { prompt: 'second task' }, request_body_truncated: false
    } })
    render(true)
    await flushPromises()
    await button('task_1').trigger('click')
    await button('task_2').trigger('click')
    await flushPromises()
    pending.resolve({ data: {
      task_id: 'task_1', status: 'failed', provider_status: 'failed', error_message: 'STALE TASK ONE',
      request_body: { prompt: 'first task' }, request_body_truncated: false
    } })
    await flushPromises()
    expect(wrapper!.get('[role=dialog]').text()).toContain('Task two failed')
    expect(wrapper!.get('[role=dialog]').text()).not.toContain('STALE TASK ONE')
    expect(wrapper!.get('[role=dialog]').text()).not.toContain('first task')
  })

  it('opens image request and upstream error JSON from the task ID', async () => {
    get.mockResolvedValueOnce(page([task({ type: 'image', task_id: 'img_1', model: 'mj2-midjourney', has_result: false })]))
      .mockResolvedValueOnce({ data: {
        task_id: 'img_1', request_body: { model: 'mj2-midjourney', images: ['[REDACTED]'] }, request_body_truncated: false,
        upstream_status_code: 400,
        upstream_response_body: { id: 'task_provider_image', error: { message: 'references must contain at most 10 images' } },
        upstream_response_body_truncated: false
      } })
    render(true)
    await flushPromises()
    await button('img_1').trigger('click')
    await flushPromises()
    const dialog = wrapper!.get('[role=dialog]')
    expect(dialog.text()).toContain('"model": "mj2-midjourney"')
    expect(dialog.text()).toContain('task_provider_image')
    expect(dialog.text()).toContain('references must contain at most 10 images')
    expect(dialog.text()).toContain('HTTP 400')
    expect(get).toHaveBeenCalledWith('/admin/task-logs/image/img_1/diagnostics', expect.anything())
    await button('common.close').trigger('click')
    await button('taskLogs.view').trigger('click')
    expect(wrapper!.get('[role=dialog]').text()).not.toContain('taskLogs.requestBody')
  })
})

describe('task log results', () => {
  it('shows media loading and a preview title instead of task metadata while fetching', async () => {
    const pending = deferred<{ data: Blob }>()
    get.mockResolvedValueOnce(page([task()])).mockReturnValueOnce(pending.promise)
    render(true)
    await flushPromises()
    await button('taskLogs.preview').trigger('click')
    expect(wrapper!.get('[role=dialog] h2').text()).toBe('taskLogs.videoPreview')
    expect(wrapper!.get('[role=dialog]').text()).not.toContain('taskLogs.rawStatus')
    expect(wrapper!.get('[role=status]').text()).toContain('taskLogs.loadingMedia')
    pending.resolve({ data: new Blob(['video'], { type: 'video/mp4' }) })
    await flushPromises()
  })

  it('shows in-flight download and completion feedback', async () => {
    const pending = deferred<{ data: Blob }>()
    get.mockResolvedValueOnce(page([task()])).mockReturnValueOnce(pending.promise)
    render()
    await flushPromises()
    await button('taskLogs.download').trigger('click')
    expect(wrapper!.text()).toContain('taskLogs.downloading')
    pending.resolve({ data: new Blob(['video'], { type: 'video/mp4' }) })
    await flushPromises()
    expect(saveAs).toHaveBeenCalled()
    expect(showSuccess).toHaveBeenCalledWith('taskLogs.downloadStarted')
  })

  it('restarts an interrupted video download and saves only the complete retry', async () => {
    const retry = deferred<{ data: Blob }>()
    const video = new Blob(['complete video'], { type: 'video/mp4' })
    get.mockResolvedValueOnce(page([task()])).mockImplementationOnce(async (_, config) => {
      config.onDownloadProgress({ loaded: 5 * 1024 * 1024 })
      throw { code: 'ERR_NETWORK' }
    }).mockReturnValueOnce(retry.promise)
    render()
    await flushPromises()
    await button('taskLogs.download').trigger('click')
    await flushPromises()
    expect(get).toHaveBeenCalledTimes(2)
    expect(wrapper!.text()).toContain('taskLogs.downloading 5.0 MB')
    expect(saveAs).not.toHaveBeenCalled()
    await vi.advanceTimersByTimeAsync(1000)
    expect(get).toHaveBeenCalledTimes(3)
    expect(get).toHaveBeenLastCalledWith('/task-logs/video/task_1/content', expect.objectContaining({
      responseType: 'blob', timeout: 0, signal: get.mock.calls[1][1].signal, onDownloadProgress: expect.any(Function)
    }))
    expect(wrapper!.text()).toContain('taskLogs.downloading 0.0 MB')
    get.mock.calls[2][1].onDownloadProgress({ loaded: 2 * 1024 * 1024 })
    await flushPromises()
    expect(wrapper!.text()).toContain('taskLogs.downloading 2.0 MB')
    retry.resolve({ data: video })
    await flushPromises()
    expect(saveAs).toHaveBeenCalledTimes(1)
    expect(saveAs.mock.calls[0][0]).toBe(video)
    expect(showError).not.toHaveBeenCalled()
  })

  it.each([
    { status: 206, data: new Blob(['part']) },
    { status: 200, data: new Blob() },
    { status: 200, data: new Blob(['part']), headers: { 'content-length': '10' } }
  ])('never saves an incomplete video after two attempts (case %#)', async response => {
    get.mockResolvedValueOnce(page([task()])).mockResolvedValue(response)
    render()
    await flushPromises()
    await button('taskLogs.download').trigger('click')
    await vi.advanceTimersByTimeAsync(3000)
    expect(saveAs).not.toHaveBeenCalled()
    expect(get).toHaveBeenCalledTimes(3)
    expect(showError).toHaveBeenCalledWith('taskLogs.resultFailed')
    expect(showSuccess).not.toHaveBeenCalled()
  })

  it.each([502, 503, 504])('retries a temporary HTTP %i response', async status => {
    const video = new Blob(['complete video'], { type: 'video/mp4' })
    get.mockResolvedValueOnce(page([task()])).mockRejectedValueOnce({ status }).mockResolvedValueOnce({ data: video })
    render()
    await flushPromises()
    await button('taskLogs.download').trigger('click')
    expect(saveAs).not.toHaveBeenCalled()
    await vi.advanceTimersByTimeAsync(500)
    await flushPromises()
    expect(get).toHaveBeenCalledTimes(3)
    expect(saveAs).toHaveBeenCalledWith(video, 'task_1.mp4')
  })

  it.each([400, 401, 403, 404])('does not retry permanent HTTP %i responses', async status => {
    get.mockResolvedValueOnce(page([task()])).mockRejectedValueOnce({ status })
    render()
    await flushPromises()
    await button('taskLogs.download').trigger('click')
    await vi.advanceTimersByTimeAsync(1000)
    expect(get).toHaveBeenCalledTimes(2)
    expect(saveAs).not.toHaveBeenCalled()
    expect(showError).toHaveBeenCalledWith('taskLogs.resultFailed')
  })

  it('does not retry a permanent response even when its code resembles a transport error', async () => {
    get.mockResolvedValueOnce(page([task()])).mockRejectedValueOnce({ status: 400, code: 'ERR_BAD_RESPONSE' })
    render()
    await flushPromises()
    await button('taskLogs.download').trigger('click')
    await vi.advanceTimersByTimeAsync(1000)
    expect(get).toHaveBeenCalledTimes(2)
    expect(saveAs).not.toHaveBeenCalled()
    expect(showError).toHaveBeenCalledWith('taskLogs.resultFailed')
  })

  it('retries video previews and cancels a pending retry when the preview closes', async () => {
    const video = new Blob(['complete video'], { type: 'video/mp4' })
    get.mockResolvedValueOnce(page([task()])).mockRejectedValueOnce({ code: 'ERR_NETWORK' })
      .mockResolvedValueOnce({ data: video })
    render()
    await flushPromises()
    await button('taskLogs.preview').trigger('click')
    await flushPromises()
    expect(get).toHaveBeenCalledTimes(2)
    await button('common.close').trigger('click')
    await vi.advanceTimersByTimeAsync(500)
    expect(get).toHaveBeenCalledTimes(2)
    expect(URL.createObjectURL).not.toHaveBeenCalled()
  })

  it('shows a video preview after the retry downloads it completely', async () => {
    const video = new Blob(['complete video'], { type: 'video/mp4' })
    get.mockResolvedValueOnce(page([task()])).mockRejectedValueOnce({ status: 0, code: 'ECONNABORTED' })
      .mockResolvedValueOnce({ data: video })
    render()
    await flushPromises()
    await button('taskLogs.preview').trigger('click')
    await flushPromises()
    expect(URL.createObjectURL).not.toHaveBeenCalled()
    await vi.advanceTimersByTimeAsync(500)
    await flushPromises()
    expect(get).toHaveBeenCalledTimes(3)
    expect(URL.createObjectURL).toHaveBeenCalledWith(video)
    expect(wrapper!.get('video').attributes('src')).toBe('blob:preview')
  })

  it('shows preview failures inside the media dialog', async () => {
    get.mockResolvedValueOnce(page([task()])).mockRejectedValueOnce(new Error('Upstream content expired'))
    render()
    await flushPromises()
    await button('taskLogs.preview').trigger('click')
    await flushPromises()
    expect(wrapper!.get('[role=alert]').text()).toContain('Upstream content expired')
    expect(wrapper!.find('video').exists()).toBe(false)
  })

  it('does not show a 100 percent completion bar for unsuccessful terminal tasks', async () => {
    get.mockResolvedValueOnce(page(['failed', 'cancelled', 'expired'].map((status, i) => task({
      task_id: `task_${i}`, status: status as TaskLog['status'], progress: 100, has_result: false
    }))))
    render()
    await flushPromises()
    expect(wrapper!.findAll('[role=progressbar]')).toHaveLength(0)
    expect(wrapper!.text()).not.toContain('100%')
  })

  it.each([false, true])('previews and downloads completed video without a public URL (admin=%s)', async admin => {
    const video = new Blob(['video'], { type: 'video/mp4' })
    get.mockResolvedValueOnce(page([task()])).mockResolvedValue({ data: video })
    render(admin)
    await flushPromises()
    expect(wrapper!.text()).toContain('taskLogs.download')
    await button('taskLogs.preview').trigger('click')
    await flushPromises()
    expect(wrapper!.get('video').attributes('src')).toBe('blob:preview')
    expect(get).toHaveBeenCalledWith(`${admin ? '/admin' : ''}/task-logs/video/task_1/content`, expect.objectContaining({ responseType: 'blob', timeout: 0 }))
    await button('taskLogs.download').trigger('click')
    await flushPromises()
    expect(saveAs).toHaveBeenCalledWith(video, 'task_1.mp4')
    await button('common.close').trigger('click')
    expect(URL.revokeObjectURL).toHaveBeenCalledWith('blob:preview')
  })

  it('clears the previous video when viewing a different task', async () => {
    get.mockResolvedValueOnce(page([task(), task({ task_id: 'task_2' })])).mockResolvedValue({ data: new Blob(['video']) })
    render()
    await flushPromises()
    await button('taskLogs.preview').trigger('click')
    await flushPromises()
    const views = wrapper!.findAll('button').filter(node => node.text() === 'taskLogs.view')
    await views[1].trigger('click')
    expect(wrapper!.find('video').exists()).toBe(false)
    expect(wrapper!.get('[role=dialog]').text()).toContain('task_2')
    expect(URL.revokeObjectURL).toHaveBeenCalledWith('blob:preview')
  })

  it('does not reopen a closed preview when content finishes loading', async () => {
    const pending = deferred<{ data: Blob }>()
    get.mockResolvedValueOnce(page([task()])).mockReturnValueOnce(pending.promise)
    render()
    await flushPromises()
    await button('taskLogs.preview').trigger('click')
    expect(wrapper!.find('[role=dialog]').exists()).toBe(true)
    await button('common.close').trigger('click')
    pending.resolve({ data: new Blob(['video']) })
    await flushPromises()
    expect(wrapper!.find('[role=dialog]').exists()).toBe(false)
    expect(URL.createObjectURL).not.toHaveBeenCalled()
  })

  it('discards a pending preview when changing filters', async () => {
    const pending = deferred<{ data: Blob }>()
    get.mockResolvedValueOnce(page([task()])).mockReturnValueOnce(pending.promise).mockResolvedValueOnce(page([]))
    render()
    await flushPromises()
    await button('taskLogs.preview').trigger('click')
    wrapper!.findAllComponents({ name: 'Select' })[0].vm.$emit('change', 'image')
    await flushPromises()
    pending.resolve({ data: new Blob(['old video']) })
    await flushPromises()
    expect(wrapper!.find('[role=dialog]').exists()).toBe(false)
    expect(URL.createObjectURL).not.toHaveBeenCalled()
  })

  it.each([false, true])('previews each image and downloads the selected image (admin=%s)', async admin => {
    const image = new Blob(['image'], { type: 'image/webp' })
    get.mockResolvedValueOnce(page([task({ type: 'image', task_id: 'imgtask_1', request_mode: 'async', item_count: 2, success_count: 2 })])).mockResolvedValue({ data: image })
    render(admin)
    await flushPromises()
    expect(wrapper!.text()).toContain('taskLogs.types.image')
    await button('taskLogs.preview').trigger('click')
    await flushPromises()
    expect(wrapper!.get('[role=dialog] img').attributes('src')).toBe('blob:preview')
    await button('common.next').trigger('click')
    await flushPromises()
    expect(get).toHaveBeenLastCalledWith(`${admin ? '/admin' : ''}/task-logs/image/imgtask_1/content`, expect.objectContaining({ params: { index: 1 }, responseType: 'blob' }))
    const downloads = wrapper!.findAll('[role=dialog] button').filter(node => node.text() === 'taskLogs.download')
    expect(downloads).toHaveLength(1)
    await downloads[0].trigger('click')
    await flushPromises()
    expect(saveAs).toHaveBeenCalledWith(image, 'imgtask_1-2.webp')
  })

  it('keeps the batch image zip download', async () => {
    const zip = new Blob(['zip'], { type: 'application/zip' })
    get.mockResolvedValueOnce(page([task({ type: 'batch_image', task_id: 'batch_1' })])).mockResolvedValue({ data: zip })
    render(true)
    await flushPromises()
    await button('taskLogs.download').trigger('click')
    await flushPromises()
    expect(get).toHaveBeenLastCalledWith('/admin/task-logs/batch-image/batch_1/download', expect.objectContaining({ responseType: 'blob' }))
    expect(saveAs).toHaveBeenCalledWith(zip, 'batch_1.zip')
  })
})

describe('task list', () => {
  it.each([false, true])('displays image and batch failure reasons without losing the partial download (admin=%s)', async admin => {
    get.mockResolvedValueOnce(page([
      task({ type: 'image', task_id: 'img_1', status: 'failed', raw_status: 'failed', has_result: false, error_message: '请求过于频繁' }),
      task({ type: 'batch_image', task_id: 'batch_1', item_count: 2, success_count: 1, fail_count: 1, error_message: '参考图审核失败' }),
      task({ type: 'batch_image', task_id: 'batch_2', status: 'failed', raw_status: 'failed', has_result: false, error_message: '分辨率不支持' })
    ]))
    render(admin)
    await flushPromises()
    const rows = wrapper!.findAll('.task-list > li')
    expect(rows[0].get('.state').text()).toContain('请求过于频繁')
    expect(rows[1].get('.state').text()).toContain('taskLogs.batchFailedCount')
    expect(rows[1].get('.state').text()).toContain('参考图审核失败')
    expect(rows[1].get('.actions').text()).toContain('taskLogs.download')
    expect(rows[2].get('.state').text()).toContain('分辨率不支持')
    expect(get).toHaveBeenCalledTimes(1)
  })

  it('shows concise resolution and generation or batch counts beside each task type', async () => {
    get.mockResolvedValueOnce(page([
      task({ resolution: '720p', seconds: 8 }),
      task({ type: 'batch_image', task_id: 'batch_1', item_count: 20, success_count: 11 }),
      task({ type: 'image', task_id: 'image_1', item_count: 2, success_count: 1 })
    ]))
    render()
    await flushPromises()
    const rows = wrapper!.findAll('.task-list > li')
    expect(rows[0].find('.classification').text()).toContain('720p · 8s')
    expect(rows[1].find('.classification').text()).toContain('taskLogs.batchItems')
    expect(rows[2].find('.classification').text()).toContain('taskLogs.imageItems')
  })

  it('keeps an omitted cost-known flag distinct from a confirmed zero cost', async () => {
    get.mockResolvedValueOnce(page([
      task({ type: 'image', cost_usd: 0 }),
      task({ type: 'image', task_id: 'known_zero', cost_usd: 0, cost_known: true })
    ]))
    render()
    await flushPromises()
    const costs = wrapper!.findAll('.task-list .cost')
    expect(costs[0].text()).toContain('taskLogs.costUnknown')
    expect(costs[0].text()).not.toContain('$0.0000')
    expect(costs[1].text()).toContain('$0.0000')
  })

  it('updates the open bill on refund even if task status stays the same', async () => {
    const bill = (amount: number) => ({ data: { task_id: 'task_1', request: {}, billing: { final_cost_usd: amount } } })
    get.mockResolvedValueOnce(page([task({ cost_known: true })])).mockResolvedValueOnce(bill(0.8))
      .mockResolvedValueOnce(page([task({ cost_known: true, cost_usd: 0 })])).mockResolvedValueOnce(bill(0))
    render()
    await flushPromises()
    await button('taskLogs.view').trigger('click')
    await flushPromises()
    expect(wrapper!.get('[role=dialog]').text()).toContain('$0.8000')
    await vi.advanceTimersByTimeAsync(10000)
    await flushPromises()
    expect(wrapper!.get('[role=dialog]').text()).toContain('$0.0000')
  })

  it('labels a settled batch as paid even when the charge is zero', async () => {
    get.mockResolvedValueOnce(page([task({ type: 'batch_image', cost_known: true, cost_estimated: false, cost_usd: 0 })]))
    render()
    await flushPromises()
    await button('taskLogs.view').trigger('click')
    expect(wrapper!.get('[role=dialog]').text()).toContain('taskLogs.finalCost')
    expect(wrapper!.get('[role=dialog]').text()).not.toContain('taskLogs.batchCost')
  })

  it('keeps batch cost explanation in details while the list label stays short', async () => {
    get.mockResolvedValueOnce(page([task({
      type: 'batch_image', task_id: 'batch_cost', status: 'succeeded', item_count: 3,
      success_count: 3, cost_usd: 0.4, cost_known: true, cost_estimated: true
    })]))
    render()
    await flushPromises()
    expect(wrapper!.find('.task-list .cost').text()).toContain('taskLogs.estimate')
    expect(wrapper!.text()).not.toContain('taskLogs.batchCost')
    await button('taskLogs.view').trigger('click')
    await flushPromises()
    expect(wrapper!.get('[role=dialog]').text()).toContain('taskLogs.batchCost')
    expect(wrapper!.get('[role=dialog]').text()).toContain('$0.4000')
  })

  it('counts only visible statuses and resets all filters after a search', async () => {
    const res = page([task({ status: 'running', raw_status: 'running', progress: 30 }), task({ task_id: 'task_2', status: 'failed', raw_status: 'failed', progress: 100 })])
    res.data.total = 31
    get.mockResolvedValue(res)
    render()
    await flushPromises()
    const overview = wrapper!.get('.legend').text()
    expect(overview).toContain('taskLogs.status.running1')
    expect(overview).toContain('taskLogs.status.failed1')
    expect(overview).not.toContain('31')
    await wrapper!.get('[aria-label="taskLogs.columns.taskId"]').setValue('task_2')
    await wrapper!.get('[aria-label="taskLogs.columns.platform"]').setValue('openai')
    await button('common.search').trigger('click')
    await flushPromises()
    expect(get).toHaveBeenLastCalledWith('/task-logs', expect.objectContaining({
      params: expect.objectContaining({ platform: 'openai', task_id: 'task_2', page: 1 })
    }))
    await button('taskLogs.reset').trigger('click')
    await flushPromises()
    expect(get).toHaveBeenLastCalledWith('/task-logs', expect.objectContaining({
      params: expect.objectContaining({ platform: undefined, task_id: undefined, status: undefined, page: 1 })
    }))
  })

  it('recovers from a failed list request without showing an empty state', async () => {
    get.mockRejectedValueOnce(new Error('Unavailable')).mockResolvedValueOnce(page([]))
    render()
    await flushPromises()
    expect(wrapper!.get('[role=alert]').text()).toContain('taskLogs.loadFailed')
    expect(wrapper!.text()).not.toContain('taskLogs.empty')
    await button('common.tryAgain').trigger('click')
    await flushPromises()
    expect(wrapper!.text()).toContain('taskLogs.empty')
  })
})

describe('task log refresh', () => {
  it('renders upstream progress every ten seconds and stops at completion', async () => {
    get.mockResolvedValueOnce(page([task({ status: 'running', progress: 12, has_result: false })]))
      .mockResolvedValueOnce(page([task({ status: 'running', progress: 68, has_result: false })]))
      .mockResolvedValueOnce(page([task()]))
    render()
    await flushPromises()
    expect(wrapper!.get('[role=progressbar]').attributes('aria-valuenow')).toBe('12')
    await vi.advanceTimersByTimeAsync(10_000)
    expect(wrapper!.get('[role=progressbar]').attributes('aria-valuenow')).toBe('68')
    await vi.advanceTimersByTimeAsync(10_000)
    expect(wrapper!.get('[role=progressbar]').attributes('aria-valuenow')).toBe('100')
    await vi.advanceTimersByTimeAsync(30_000)
    expect(get).toHaveBeenCalledTimes(3)
  })

  it('does not refresh hidden pages', async () => {
    get.mockResolvedValue(page([task({ status: 'running', has_result: false })]))
    render()
    await flushPromises()
    vi.spyOn(document, 'hidden', 'get').mockReturnValue(true)
    await vi.advanceTimersByTimeAsync(30_000)
    expect(get).toHaveBeenCalledTimes(1)
  })

  it('does not start overlapping automatic refresh requests', async () => {
    const pending = deferred<ReturnType<typeof page>>()
    get.mockResolvedValueOnce(page([task({ status: 'running', has_result: false })])).mockReturnValue(pending.promise)
    render()
    await flushPromises()
    await vi.advanceTimersByTimeAsync(30_000)
    expect(get).toHaveBeenCalledTimes(2)
    pending.resolve(page([task()]))
    await flushPromises()
  })

  it('discards an outdated list response after a manual refresh', async () => {
    const pending = deferred<ReturnType<typeof page>>()
    get.mockResolvedValueOnce(page([task({ status: 'running', progress: 12 })])).mockReturnValueOnce(pending.promise).mockResolvedValueOnce(page([task()]))
    render()
    await flushPromises()
    await vi.advanceTimersByTimeAsync(10_000)
    await button('common.refresh').trigger('click')
    await flushPromises()
    pending.resolve(page([task({ status: 'running', progress: 68 })]))
    await flushPromises()
    expect(wrapper!.get('[role=progressbar]').attributes('aria-valuenow')).toBe('100')
  })
})
