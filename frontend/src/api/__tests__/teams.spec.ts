import { beforeEach, describe, expect, it, vi } from 'vitest'
import { apiClient } from '../client'

vi.mock('../client', () => ({ apiClient: { get: vi.fn(), post: vi.fn(), delete: vi.fn() } }))

describe('team API contracts', () => {
  beforeEach(() => vi.clearAllMocks())

  it('previews invites by query token and accepts them in a POST body', async () => {
    const { teamsAPI } = await import('../teams')
    vi.mocked(apiClient.get).mockResolvedValue({ data: { valid: true } })
    vi.mocked(apiClient.post).mockResolvedValue({ data: { team_id: 42 } })
    expect(await teamsAPI.getInvitationPreview('inv+ite')).toEqual({ valid: true })
    expect(apiClient.get).toHaveBeenCalledWith('/teams/invitations/preview', { params: { token: 'inv+ite' } })
    expect(await teamsAPI.acceptInvitationByToken('inv+ite')).toEqual({ team_id: 42 })
    expect(apiClient.post).toHaveBeenCalledWith('/teams/invitations/accept', { token: 'inv+ite' })
  })

  it('submits wallet and dissolve verification inside the request body', async () => {
    const { teamsAPI } = await import('../teams')
    vi.mocked(apiClient.post).mockResolvedValue({ data: { team_balance: 19 } })
    vi.mocked(apiClient.delete).mockResolvedValue({ data: { refunded_amount: 19 } })
    const verification = { method: 'totp', totp_code: '123456' } as const
    await teamsAPI.withdrawFromTeam(42, { amount: 1, ref_id: 'withdraw-42', verification })
    expect(apiClient.post).toHaveBeenCalledWith('/teams/42/wallet/withdraw', { amount: 1, ref_id: 'withdraw-42', verification })
    await teamsAPI.dissolveTeam(42, { verification })
    expect(apiClient.delete).toHaveBeenCalledWith('/teams/42', { data: { verification } })
  })

  it('uses the administrator balance endpoint with a signed adjustment and retry reference', async () => {
    const { adminTeamsAPI } = await import('../admin/teams')
    vi.mocked(apiClient.post).mockResolvedValue({ data: { team_balance: 17 } })
    expect(await adminTeamsAPI.adjustBalance(42, { amount: -2, ref_id: 'adjust-42' })).toEqual({ team_balance: 17 })
    expect(apiClient.post).toHaveBeenCalledWith('/admin/teams/42/balance', { amount: -2, ref_id: 'adjust-42' })
  })
})
