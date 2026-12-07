import { flushPromises, mount } from '@vue/test-utils'
import { beforeEach, describe, expect, it, vi } from 'vitest'
import LoginView from '@/views/auth/LoginView.vue'

const { getPublicSettingsMock, pushMock, query, login, loginWithPasskey, login2FA } = vi.hoisted(() => ({
  getPublicSettingsMock: vi.fn(),
  pushMock: vi.fn(),
  query: {} as { redirect?: string }, login: vi.fn(), loginWithPasskey: vi.fn(), login2FA: vi.fn()
}))

const publicSettings = {
  registration_enabled: true,
  turnstile_enabled: false,
  turnstile_site_key: '',
  tencent_captcha_enabled: false,
  tencent_captcha_app_id: '',
  aliyun_captcha_enabled: false,
  aliyun_captcha_scene_id: '',
  aliyun_captcha_prefix: '',
  linuxdo_oauth_enabled: false,
  dingtalk_oauth_enabled: false,
  wechat_oauth_enabled: false,
  backend_mode_enabled: false,
  oidc_oauth_enabled: false,
  oidc_oauth_provider_name: 'OIDC',
  github_oauth_enabled: false,
  google_oauth_enabled: false,
  password_reset_enabled: false,
  passkey_enabled: false,
  login_agreement_enabled: false,
  login_agreement_documents: []
}

vi.mock('vue-router', () => ({
  useRouter: () => ({
    push: pushMock,
    currentRoute: { value: { query } }
  })
}))

vi.mock('vue-i18n', () => ({
  createI18n: () => ({
    global: {
      t: (key: string) => key
    }
  }),
  useI18n: () => ({
    t: (key: string) => key
  })
}))

vi.mock('@/stores', () => ({
  useAuthStore: () => ({
    login, loginWithPasskey, login2FA
  }),
  useAppStore: () => ({
    showError: vi.fn(),
    showSuccess: vi.fn(),
    showWarning: vi.fn()
  })
}))

vi.mock('@/api/auth', () => ({
  buildOAuthLoginStartURL: vi.fn(),
  getPublicSettings: (...args: unknown[]) => getPublicSettingsMock(...args),
  isTotp2FARequired: (res?: { temp_token?: string }) => !!res?.temp_token,
  isWeChatWebOAuthEnabled: vi.fn(() => false),
  startOAuthLogin: vi.fn()
}))

function mountLogin() {
  return mount(LoginView, {
    global: {
      stubs: {
        AuthLayout: { template: '<div><slot /><slot name="footer" /></div>' },
        DingTalkOAuthSection: true,
        EmailOAuthButtons: true,
        Icon: true,
        LinuxDoOAuthSection: true,
        LoginAgreementPrompt: true,
        OidcOAuthSection: true,
        RouterLink: { template: '<a><slot /></a>' },
        TotpLoginModal: { name: 'TotpLoginModal', template: '<div />', methods: { setVerifying: vi.fn() } },
        TurnstileWidget: true,
        WechatOAuthSection: true,
        transition: false
      }
    }
  })
}

describe('LoginView registration entry', () => {
  beforeEach(() => {
    getPublicSettingsMock.mockReset()
    pushMock.mockReset()
    login.mockReset()
    delete query.redirect
    getPublicSettingsMock.mockResolvedValue(publicSettings)
  })

  it.each(['password', 'passkey', 'totp'])('returns to the invite preview after %s sign-in', async (method) => {
    query.redirect = '/teams/invite/example'
    vi.stubGlobal('PublicKeyCredential', class {})
    getPublicSettingsMock.mockResolvedValue({ ...publicSettings, passkey_enabled: true })
    try {
      const wrapper = mountLogin()
      await flushPromises()
      if (method === 'passkey') {
        await wrapper.findAll('button').find(button => button.text().includes('auth.passkeySignIn'))!.trigger('click')
        expect(loginWithPasskey).toHaveBeenCalled()
      } else {
        if (method === 'totp') login.mockResolvedValueOnce({ temp_token: 'temporary' })
        await wrapper.get('#email').setValue('user@example.test')
        await wrapper.get('#password').setValue('sample-password')
        await wrapper.get('form').trigger('submit.prevent')
        await flushPromises()
        if (method === 'totp') {
          expect(pushMock).not.toHaveBeenCalled()
          wrapper.getComponent({ name: 'TotpLoginModal' }).vm.$emit('verify', '123456')
          expect(login2FA).toHaveBeenCalledWith('temporary', '123456')
        }
      }
      await flushPromises()
      expect(pushMock).toHaveBeenCalledWith(query.redirect)
      wrapper.unmount()
    } finally { vi.unstubAllGlobals() }
  })

  it('shows the registration entry when registration is enabled', async () => {
    const wrapper = mountLogin()
    await flushPromises()

    expect(wrapper.text()).toContain('auth.signUp')
  })

  it('hides the registration entry when registration is disabled', async () => {
    getPublicSettingsMock.mockResolvedValueOnce({
      ...publicSettings,
      registration_enabled: false
    })

    const wrapper = mountLogin()
    await flushPromises()

    expect(wrapper.text()).not.toContain('auth.signUp')
  })
})
