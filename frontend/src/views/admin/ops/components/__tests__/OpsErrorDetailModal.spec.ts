import { flushPromises, shallowMount } from '@vue/test-utils'
import { beforeEach, describe, expect, it, vi } from 'vitest'
import OpsErrorDetailModal from '../OpsErrorDetailModal.vue'

const mocks = vi.hoisted(() => ({
  getRequestErrorDetail: vi.fn(),
  listRequestErrorUpstreamErrors: vi.fn(),
  fetchVideoTaskDiagnostics: vi.fn()
}))

vi.mock('@/api/admin/ops', () => ({
  opsAPI: {
    getRequestErrorDetail: mocks.getRequestErrorDetail,
    getUpstreamErrorDetail: vi.fn(),
    listRequestErrorUpstreamErrors: mocks.listRequestErrorUpstreamErrors
  }
}))

vi.mock('@/api/taskLogs', () => ({
  fetchVideoTaskDiagnostics: mocks.fetchVideoTaskDiagnostics
}))

vi.mock('@/stores', () => ({
  useAppStore: () => ({ showError: vi.fn() })
}))

vi.mock('vue-i18n', async (importOriginal) => {
  const actual = await importOriginal<typeof import('vue-i18n')>()
  return {
    ...actual,
    useI18n: () => ({ t: (key: string) => key })
  }
})

describe('OpsErrorDetailModal', () => {
  beforeEach(() => {
    mocks.getRequestErrorDetail.mockReset()
    mocks.listRequestErrorUpstreamErrors.mockReset()
    mocks.fetchVideoTaskDiagnostics.mockReset()
    mocks.listRequestErrorUpstreamErrors.mockResolvedValue({ items: [] })
  })

  it('prioritizes upstream root cause and deduplicates diagnostic payloads', async () => {
    mocks.getRequestErrorDetail.mockResolvedValue({
      id: 1,
      created_at: '2026-08-19T00:00:00Z',
      phase: 'request',
      type: 'upstream_error',
      error_owner: 'provider',
      error_source: 'gateway',
      severity: 'P1',
      status_code: 502,
      upstream_status_code: 429,
      platform: 'openai',
      model: 'gpt-5.6',
      resolved: false,
      request_id: 'rid-1',
      message: 'All available accounts exhausted',
      error_body: '{"error":"same"}',
      upstream_error_message: 'provider rate limit exhausted',
      upstream_error_detail: '{"error":"same"}',
      upstream_errors: '[]',
      account_name: 'account',
      group_name: 'group',
      is_business_limited: false
    })

    const wrapper = shallowMount(OpsErrorDetailModal, {
      props: { show: true, errorId: 1, errorType: 'request' },
      global: {
        stubs: {
          BaseDialog: { template: '<div><slot /></div>' },
          Icon: true
        }
      }
    })
    await flushPromises()

    expect(wrapper.text()).toContain('provider rate limit exhausted')
    expect(wrapper.text()).toContain('admin.ops.errorDetail.upstreamStatus')
    expect(wrapper.text()).toContain('429')
    expect(wrapper.findAll('pre')).toHaveLength(2)
    expect(wrapper.text()).not.toContain('admin.ops.errorDetail.payloads.upstream_detail')
  })

  it('shows the recovered video task failure separately from the HTTP response code', async () => {
    mocks.getRequestErrorDetail.mockResolvedValue({
      id: 95050,
      created_at: '2026-12-15T03:06:28Z',
      phase: 'upstream',
      type: 'video_task_failed',
      error_owner: 'provider',
      error_source: 'gateway',
      severity: 'P3',
      status_code: 200,
      platform: 'openai_video',
      model: 'seedance-2.5-c',
      resolved: false,
      request_id: 'video:task_b5e6670a74c26c88cb3d15436ebd97f6:charge',
      message: 'video task task_b5e6670a74c26c88cb3d15436ebd97f6 failed',
      error_body: '',
      upstream_errors: '[]',
      is_business_limited: false
    })
    mocks.fetchVideoTaskDiagnostics.mockResolvedValue({
      task_id: 'task_b5e6670a74c26c88cb3d15436ebd97f6',
      status: 'failed',
      provider_status: 'failed',
      error_message: '视频生成超时，请稍后重试。',
      request_body: null,
      request_body_truncated: false
    })

    const wrapper = shallowMount(OpsErrorDetailModal, {
      props: { show: true, errorId: 95050, errorType: 'request' },
      global: { stubs: { BaseDialog: { template: '<div><slot /></div>' }, Icon: true } }
    })
    await flushPromises()

    expect(mocks.fetchVideoTaskDiagnostics).toHaveBeenCalledWith('task_b5e6670a74c26c88cb3d15436ebd97f6', expect.anything())
    expect(wrapper.text()).toContain('admin.ops.errorDetail.videoTaskResult')
    expect(wrapper.text()).toContain('taskLogs.status.failed')
    expect(wrapper.text()).toContain('视频生成超时，请稍后重试。')
    expect(wrapper.text()).toContain('200')
    expect(wrapper.text().indexOf('admin.ops.errorDetail.videoTaskResult')).toBeLessThan(wrapper.text().indexOf('admin.ops.errorDetail.rootCause'))
    expect(wrapper.text().indexOf('admin.ops.errorDetail.rootCause')).toBeLessThan(wrapper.text().indexOf('admin.ops.errorDetail.requestId'))
    wrapper.unmount()
  })

  it('does not recover task details unless the error type and request ID both match', async () => {
    mocks.getRequestErrorDetail.mockResolvedValue({
      id: 3,
      created_at: '2026-12-15T03:06:28Z',
      phase: 'upstream',
      type: 'video_task_failed',
      error_owner: 'provider',
      error_source: 'gateway',
      severity: 'P3',
      status_code: 200,
      platform: 'openai_video',
      model: 'seedance-2.5-c',
      resolved: false,
      request_id: 'video:task_not-a-valid-id:charge',
      message: 'Video task failed',
      error_body: '',
      upstream_errors: '[]',
      is_business_limited: false
    })
    const wrapper = shallowMount(OpsErrorDetailModal, {
      props: { show: true, errorId: 3, errorType: 'request' },
      global: { stubs: { BaseDialog: { template: '<div><slot /></div>' }, Icon: true } }
    })
    await flushPromises()
    expect(mocks.fetchVideoTaskDiagnostics).not.toHaveBeenCalled()
    wrapper.unmount()
  })

  it('does not recover video task details for a different error type', async () => {
    mocks.getRequestErrorDetail.mockResolvedValue({
      id: 4,
      created_at: '2026-12-15T03:06:28Z',
      phase: 'upstream',
      type: 'upstream_error',
      error_owner: 'provider',
      error_source: 'gateway',
      severity: 'P3',
      status_code: 200,
      platform: 'openai_video',
      model: 'seedance-2.5-c',
      resolved: false,
      request_id: 'video:task_b5e6670a74c26c88cb3d15436ebd97f6:charge',
      message: 'Video task failed',
      error_body: '',
      upstream_errors: '[]',
      is_business_limited: false
    })
    const wrapper = shallowMount(OpsErrorDetailModal, {
      props: { show: true, errorId: 4, errorType: 'request' },
      global: { stubs: { BaseDialog: { template: '<div><slot /></div>' }, Icon: true } }
    })
    await flushPromises()
    expect(mocks.fetchVideoTaskDiagnostics).not.toHaveBeenCalled()
    wrapper.unmount()
  })
})
