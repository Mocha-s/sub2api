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

describe('video task details', () => {
  it('loads task status details without placing JSON logs in the detail dialog', async () => {
    get.mockResolvedValueOnce(page([task({ status: 'failed', raw_status: 'failed', has_result: false })]))
      .mockResolvedValueOnce({ data: {
        task_id: 'task_1', status: 'failed', provider_status: 'FAILED',
        error_message: '视频生成超时，请稍后重试。',
        request_body: { model: 'sora-2', input: '[redacted]' }, request_body_truncated: false
      } })
    render(true)
    await flushPromises()
    expect(get).toHaveBeenCalledTimes(1)
    await button('taskLogs.view').trigger('click')
    await flushPromises()
    const dialog = wrapper!.get('[role=dialog]')
    expect(dialog.text()).toContain('视频生成超时，请稍后重试。')
    expect(dialog.text()).toContain('FAILED')
    expect(dialog.text()).not.toContain('taskLogs.requestBody')
    expect(get).toHaveBeenCalledWith('/admin/task-logs/video/task_1/diagnostics', expect.anything())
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
    await button('taskLogs.view').trigger('click')
    expect(wrapper!.get('[role=status]').text()).toContain('taskLogs.loadingDiagnostics')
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
    expect(get).toHaveBeenCalledTimes(1)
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
    const views = wrapper!.findAll('button').filter(node => node.text() === 'taskLogs.view')
    await views[0].trigger('click')
    await views[1].trigger('click')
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
