<template>
  <AppLayout>
    <div class="space-y-5">
      <RouterLink to="/teams" class="text-sm font-medium text-primary-600 dark:text-primary-400">{{ t('teams.workspace.backToList') }}</RouterLink>
      <p v-if="loading && !team" role="status">{{ t('common.loading') }}</p>
      <p v-if="error" role="alert" class="text-sm text-red-600 dark:text-red-400">{{ error }}</p>
      <button v-if="error" type="button" class="btn btn-secondary" @click="load">{{ t('common.refresh') }}</button>
      <template v-if="team">
        <header>
          <h1 class="break-words text-2xl font-semibold">{{ team.name }}</h1>
          <p class="mt-1 whitespace-pre-wrap break-words text-sm text-gray-500 dark:text-gray-400">{{ team.description }}</p>
          <p v-if="team.status === 'disabled'" class="mt-2 text-sm text-amber-700 dark:text-amber-400">{{ t('teams.workspace.disabledNotice') }}</p>
        </header>
        <nav class="flex flex-wrap gap-1 border-b border-gray-200 dark:border-dark-700" :aria-label="t('teams.workspace.tabsLabel')">
          <button v-for="item in tabs" :key="item" type="button" class="btn btn-ghost" :class="{ 'text-primary-600 dark:text-primary-400': tab === item }" :aria-current="tab === item ? 'page' : undefined" @click="router.push(item === 'overview' ? `/teams/${teamId}` : `/teams/${teamId}/${item}`)">{{ t(`teams.tabs.${item}`) }}</button>
        </nav>
        <section v-if="tab === 'overview'" class="card grid gap-4 p-5 text-sm sm:grid-cols-3">
          <div><p class="text-gray-500 dark:text-gray-400">{{ t('teams.overview.membersLabel') }}</p><strong>{{ team.member_count }}</strong> · {{ t(`teams.roles.${team.my_role}`) }}</div>
          <div><p class="text-gray-500 dark:text-gray-400">{{ t('teams.overview.myQuotaLabel') }}</p>{{ formatTeamUsd(team.my_quota_used) }} / {{ team.my_quota_limit ? formatTeamUsd(team.my_quota_limit) : t('teams.common.unlimited') }}</div>
          <div v-if="team.balance != null"><p class="text-gray-500 dark:text-gray-400">{{ t('teams.overview.balanceLabel') }}</p><strong>{{ formatTeamUsd(team.balance) }}</strong></div>
        </section>
        <template v-if="tab === 'members'">
          <DataTable :columns="memberColumns" :data="members" :loading="loading" row-key="id">
            <template #cell-role="{ value }">{{ t(`teams.roles.${value}`) }}</template>
            <template #cell-status="{ value }">{{ t(`teams.memberStatus.${value}`) }}</template>
            <template #cell-quota="{ row }">{{ row.quota_used == null ? '—' : formatTeamUsd(row.quota_used) }} / {{ row.quota_limit == null ? '—' : row.quota_limit ? formatTeamUsd(row.quota_limit) : t('teams.common.unlimited') }}</template>
            <template #cell-actions="{ row }">
              <div v-if="canManageMember(row)" class="flex flex-wrap gap-2">
                <button type="button" class="btn btn-secondary btn-sm" @click="open('member', row)">{{ t('common.edit') }}</button>
                <button type="button" class="btn btn-secondary btn-sm" @click="confirmAction(t('teams.members.resetQuota'), () => teamsAPI.resetMemberQuota(teamId, row.user_id))">{{ t('teams.members.resetQuota') }}</button>
                <button type="button" class="btn btn-danger btn-sm" @click="confirmAction(t('teams.members.removeConfirmMessage', { name: row.username }), () => teamsAPI.removeMember(teamId, row.user_id))">{{ t('teams.members.remove') }}</button>
              </div>
            </template>
          </DataTable>
          <section v-if="manager" class="space-y-3">
            <div class="flex flex-wrap items-center justify-between gap-2">
              <h2 class="text-lg font-semibold">{{ t('teams.invitations.title') }}</h2>
              <button v-if="writable" type="button" class="btn btn-primary" @click="open('invite')">{{ t('teams.invitations.createAction') }}</button>
            </div>
            <DataTable :columns="inviteColumns" :data="invites" :loading="loading" row-key="id">
              <template #cell-invite_type="{ value }">{{ t(`teams.inviteTypes.${value}`) }}</template>
              <template #cell-status="{ value }">{{ t(`teams.inviteStatus.${value}`) }}</template>
              <template #cell-expires_at="{ value }">{{ formatTeamDateTime(value) }}</template>
              <template #cell-actions="{ row }">
                <button v-if="writable && row.status === 'pending'" type="button" class="btn btn-danger btn-sm" @click="confirmAction(t('teams.invitations.revokeConfirmMessage'), () => teamsAPI.revokeInvitation(teamId, row.id))">{{ t('teams.invitations.revoke') }}</button>
              </template>
            </DataTable>
          </section>
        </template>
        <TeamNavigation v-if="tab === 'keys' || tab === 'usage'" :section="tab" :team-id="teamId" />
        <template v-if="tab === 'keys'">
          <button v-if="writable && (manager || team.allow_member_key_creation)" type="button" class="btn btn-primary" @click="open('key')">{{ t('teams.keys.createAction') }}</button>
          <DataTable :columns="keyColumns" :data="keys" :loading="loading" row-key="id">
            <template #cell-key_prefix="{ value }"><code>{{ value || '—' }}</code></template>
            <template #cell-status="{ value }">{{ t(`teams.keys.status.${value}`, value) }}</template>
            <template #cell-actions="{ row }">
              <div v-if="canManageKey(row)" class="flex flex-wrap gap-2">
                <button type="button" class="btn btn-secondary btn-sm" @click="open('key', row)">{{ t('common.edit') }}</button>
                <button v-if="row.user_id === auth.user?.id && row.status !== 'disabled'" type="button" class="btn btn-secondary btn-sm" @click="open('rotate', row)">{{ t('teams.keys.regenerateAction') }}</button>
                <button type="button" class="btn btn-danger btn-sm" @click="confirmAction(t('teams.keys.deleteConfirmMessage', { name: row.name }), () => teamsAPI.deleteTeamAPIKey(teamId, row.id))">{{ t('common.delete') }}</button>
              </div>
            </template>
          </DataTable>
        </template>
        <template v-if="tab === 'usage'">
          <form class="card flex flex-wrap items-end gap-3 p-4" @submit.prevent="applyUsage">
            <label><span class="input-label">{{ t('teams.usage.startDate') }}</span><input v-model="startDate" type="date" class="input" :max="endDate || undefined" /></label>
            <label><span class="input-label">{{ t('teams.usage.endDate') }}</span><input v-model="endDate" type="date" class="input" :min="startDate || undefined" /></label>
            <label><span class="input-label">{{ t('teams.usage.modelFilter') }}</span><input v-model.trim="model" class="input" /></label>
            <button type="submit" class="btn btn-primary">{{ t('common.search') }}</button>
          </form>
          <p v-if="usageSummary" class="text-sm">{{ t('teams.usage.requestsCount', { count: usageSummary.requests }) }} · {{ t('teams.usage.actualCost') }} {{ formatTeamUsd(usageSummary.actual_cost) }}</p>
          <DataTable :columns="usageColumns" :data="usage" :loading="loading" row-key="id">
            <template #cell-created_at="{ value }">{{ formatTeamDateTime(value) }}</template>
            <template #cell-actual_cost="{ value }">{{ formatTeamUsd(value, 4) }}</template>
          </DataTable>
          <section v-if="manager && usageSummary?.members?.length">
            <h2 class="mb-2 font-semibold">{{ t('teams.usage.breakdownTitle') }}</h2>
            <DataTable :columns="breakdownColumns" :data="usageSummary.members" row-key="user_id">
              <template #cell-actual_cost="{ value }">{{ formatTeamUsd(value, 4) }}</template>
            </DataTable>
          </section>
        </template>
        <template v-if="tab === 'billing' && manager">
          <div class="card flex flex-wrap items-center justify-between gap-4 p-4">
            <div>
              <p class="text-sm text-gray-500 dark:text-gray-400">{{ t('teams.billing.availableBalance') }}</p>
              <p class="text-2xl font-semibold tabular-nums">{{ formatTeamUsd(team.balance) }}</p>
              <p class="text-sm text-gray-500 dark:text-gray-400">{{ t('teams.billing.frozenBalance') }} {{ formatTeamUsd(team.frozen_balance) }}</p>
            </div>
            <div class="flex flex-wrap gap-2">
              <button v-if="writable || debtRepaymentLimit" type="button" class="btn btn-primary" @click="open('deposit')">{{ t('teams.billing.depositAction') }}</button>
              <button v-if="owner && (team.balance ?? 0) > 0" type="button" class="btn btn-secondary" @click="open('withdraw')">{{ t('teams.billing.withdrawAction') }}</button>
            </div>
          </div>
          <DataTable :columns="ledgerColumns" :data="ledger" :loading="loading" row-key="id">
            <template #cell-action="{ value }">{{ t(`teams.ledgerActions.${value}`) }}</template>
            <template #cell-created_at="{ value }">{{ formatTeamDateTime(value) }}</template>
            <template #cell-amount="{ value }">{{ formatTeamUsd(value) }}</template>
            <template #cell-team_balance_after="{ value }">{{ formatTeamUsd(value) }}</template>
          </DataTable>
        </template>
        <Pagination v-if="total > pageSize && tab !== 'overview' && tab !== 'settings'" :total="total" :page="page" :page-size="pageSize" :show-page-size-selector="false" @update:page="changePage" />
        <section v-if="tab === 'settings' && team.my_status === 'active'" class="card flex flex-wrap gap-2 p-4">
          <button v-if="owner && writable" type="button" class="btn btn-primary" @click="open('settings')">{{ t('teams.settings.profileTitle') }}</button>
          <button v-if="owner && writable" type="button" class="btn btn-secondary" @click="open('transfer')">{{ t('teams.settings.transferAction') }}</button>
          <button v-if="owner" type="button" class="btn btn-danger" @click="open('dissolve')">{{ t('teams.settings.dissolveAction') }}</button>
          <button v-else type="button" class="btn btn-danger" @click="open('leave')">{{ t('teams.settings.leaveAction') }}</button>
        </section>
      </template>
    </div>

    <BaseDialog :show="Boolean(action)" :title="dialogTitle" @close="close">
      <form class="space-y-4" @submit.prevent="submit">
        <p v-if="action === 'confirm'">{{ confirmation?.message }}</p>
        <p v-if="action === 'rotate'">{{ t('teams.keys.regenerateHint', { name: form.name }) }}</p>
        <p v-if="action === 'leave'">{{ t('teams.settings.leaveConfirmMessage') }}</p>
        <p v-if="action === 'dissolve'">{{ t('teams.settings.dissolveWarning') }}</p>
        <template v-if="action === 'deposit' || action === 'withdraw'">
          <p class="text-sm text-gray-500 dark:text-gray-400">{{ t(`teams.billing.${action}Description`) }}</p>
          <label class="block"><span class="input-label">{{ t('teams.billing.amountLabel') }}</span><input v-model.number="form.amount" type="number" min="0.00000001" :max="action === 'deposit' ? debtRepaymentLimit ?? 1e9 : 1e9" step="any" required class="input" /></label>
          <label class="block"><span class="input-label">{{ t('teams.billing.noteLabel') }}</span><input v-model.trim="form.note" maxlength="500" class="input" /></label>
        </template>
        <template v-if="action === 'member'">
          <label class="block"><span class="input-label">{{ t('teams.members.roleLabel') }}</span><select v-model="form.role" class="input" :disabled="!owner"><option value="member">{{ t('teams.roles.member') }}</option><option value="admin">{{ t('teams.roles.admin') }}</option></select></label>
          <label class="block"><span class="input-label">{{ t('teams.members.statusLabel') }}</span><select v-model="form.memberStatus" class="input"><option value="active">{{ t('teams.memberStatus.active') }}</option><option value="suspended">{{ t('teams.memberStatus.suspended') }}</option></select></label>
          <label class="block"><span class="input-label">{{ t('teams.members.quotaLimitLabel') }}</span><input v-model.number="form.quota" type="number" min="0" step="any" required class="input" /></label>
        </template>
        <template v-if="action === 'invite'">
          <label class="block"><span class="input-label">{{ t('teams.invitations.typeLabel') }}</span><select v-model="form.inviteType" class="input"><option value="link">{{ t('teams.inviteTypes.link') }}</option><option value="direct">{{ t('teams.inviteTypes.direct') }}</option></select></label>
          <label v-if="form.inviteType === 'direct'" class="block"><span class="input-label">{{ t('teams.invitations.emailLabel') }}</span><input v-model.trim="form.email" type="email" required class="input" /></label>
          <label class="block"><span class="input-label">{{ t('teams.invitations.roleLabel') }}</span><select v-model="form.role" class="input"><option value="member">{{ t('teams.roles.member') }}</option><option v-if="owner" value="admin">{{ t('teams.roles.admin') }}</option></select></label>
          <label v-if="form.inviteType === 'link'" class="block"><span class="input-label">{{ t('teams.invitations.maxUsesLabel') }}</span><input v-model.number="form.maxUses" type="number" min="1" max="1000" required class="input" /></label>
          <label class="block"><span class="input-label">{{ t('teams.invitations.expiresHoursLabel') }}</span><input v-model.number="form.hours" type="number" min="1" max="720" required class="input" /></label>
        </template>
        <label v-if="action === 'settings' || action === 'key'" class="block"><span class="input-label">{{ t(action === 'key' ? 'teams.keys.nameLabel' : 'teams.fields.name') }}</span><input v-model.trim="form.name" maxlength="100" required class="input" /></label>
        <template v-if="action === 'key'">
          <label class="block"><span class="input-label">{{ t('teams.keys.groupLabel') }}</span><select v-model="form.group" required class="input" :disabled="dialogLoading || !!form.target"><option :value="null">{{ t('teams.keys.groupPlaceholder') }}</option><option v-if="form.target && form.group != null && !groups.some(group => group.id === form.group)" :value="form.group">#{{ form.group }}</option><option v-for="group in groups" :key="group.id" :value="group.id">{{ group.name }}</option></select></label>
          <label class="block"><span class="input-label">{{ t('teams.keys.quotaLabel') }}</span><input v-model.number="form.quota" type="number" min="0" step="any" required class="input" /></label>
          <label v-if="form.target" class="block"><span class="input-label">{{ t('teams.keys.statusLabel') }}</span><select v-model="form.keyStatus" class="input"><option value="">—</option><option value="active">{{ t('teams.status.active') }}</option><option value="inactive">{{ t('teams.status.disabled') }}</option></select></label>
        </template>
        <template v-if="action === 'settings'">
          <label class="block"><span class="input-label">{{ t('teams.fields.description') }}</span><textarea v-model.trim="form.note" maxlength="1000" class="input" /></label>
          <label class="block"><span class="input-label">{{ t('teams.fields.maxMembers') }}</span><input v-model.number="form.maxMembers" type="number" min="1" max="10000" required class="input" /></label>
          <label class="block"><span class="input-label">{{ t('teams.fields.maxApiKeys') }}</span><input v-model.number="form.maxKeys" type="number" min="1" max="10000" required class="input" /></label>
          <label class="block"><span class="input-label">{{ t('teams.fields.dailyLimitUsd') }}</span><input v-model.number="form.daily" type="number" min="0" step="any" class="input" /></label>
          <label class="block"><span class="input-label">{{ t('teams.fields.monthlyLimitUsd') }}</span><input v-model.number="form.monthly" type="number" min="0" step="any" class="input" /></label>
          <label class="flex items-center gap-2 text-sm"><input v-model="form.allowMemberKeys" type="checkbox" />{{ t('teams.fields.allowMemberKeyCreation') }}</label>
        </template>
        <label v-if="action === 'transfer'" class="block"><span class="input-label">{{ t('teams.settings.targetOwnerLabel') }}</span><select v-model="form.target" class="input" required><option :value="0">—</option><option v-for="member in members.filter(row => row.role !== 'owner' && row.status === 'active')" :key="member.user_id" :value="member.user_id">{{ member.username || `#${member.user_id}` }}</option></select></label>
        <template v-if="sensitive">
          <label class="block"><span class="input-label">{{ t('teams.security.method') }}</span><select v-model="method" class="input" @change="proof = ''"><option value="password">{{ t('teams.security.password') }}</option><option value="totp">{{ t('teams.security.totp') }}</option><option v-if="passkeyAvailable" value="passkey">{{ t('teams.security.passkey') }}</option></select></label>
          <label v-if="method === 'password'" class="block"><span class="input-label">{{ t('teams.security.password') }}</span><input v-model="proof" type="password" autocomplete="current-password" class="input" required /></label>
          <label v-if="method === 'totp'" class="block"><span class="input-label">{{ t('teams.security.totp') }}</span><input v-model.trim="proof" inputmode="numeric" autocomplete="one-time-code" class="input" pattern="[0-9]{6}" required /></label>
          <p v-if="method === 'passkey'" class="text-sm text-gray-500 dark:text-gray-400">{{ t('teams.security.passkeyHint') }}</p>
          <CaptchaChallenge
            v-if="method === 'passkey' && actionCaptcha"
            ref="captcha"
            :turnstile-enabled="false"
            turnstile-site-key=""
            :tencent-enabled="publicSettings?.tencent_captcha_enabled === true"
            :tencent-app-id="publicSettings?.tencent_captcha_app_id ?? ''"
            :tencent-region="publicSettings?.tencent_captcha_region"
            :aliyun-enabled="publicSettings?.aliyun_captcha_enabled === true"
            :aliyun-scene-id="publicSettings?.aliyun_captcha_scene_id"
            :aliyun-prefix="publicSettings?.aliyun_captcha_prefix"
            :aliyun-region="publicSettings?.aliyun_captcha_region"
          />
        </template>
        <p v-if="actionError" role="alert" class="text-sm text-red-600 dark:text-red-400">{{ actionError }}</p>
        <div class="flex justify-end gap-2">
          <button type="button" class="btn btn-secondary" :disabled="busy" @click="close">{{ t('common.cancel') }}</button>
          <button type="submit" :class="action === 'dissolve' ? 'btn btn-danger' : 'btn btn-primary'" :disabled="busy || dialogLoading">{{ t('common.confirm') }}</button>
        </div>
      </form>
    </BaseDialog>
    <BaseDialog :show="Boolean(receipt)" :title="receipt?.title ?? ''" @close="receipt = null">
      <div v-if="receipt" class="space-y-4">
        <p class="text-sm text-gray-500 dark:text-gray-400">{{ receipt.hint }}</p>
        <input readonly class="input font-mono" :aria-label="receipt.title" :value="receipt.value" @focus="($event.target as HTMLInputElement).select()" />
        <button type="button" class="btn btn-primary" @click="copy(receipt.value)">{{ t('common.copy') }}</button>
      </div>
    </BaseDialog>
    <TotpStepUpDialog :controller="stepUp" />
  </AppLayout>
</template>

<script setup lang="ts">
import { computed, onUnmounted, reactive, ref, watch } from 'vue'
import { useRoute, useRouter } from 'vue-router'
import { useI18n } from 'vue-i18n'
import AppLayout from '@/components/layout/AppLayout.vue'
import TeamNavigation from '@/components/user/TeamNavigation.vue'
import BaseDialog from '@/components/common/BaseDialog.vue'
import DataTable from '@/components/common/DataTable.vue'
import Pagination from '@/components/common/Pagination.vue'
import TotpStepUpDialog from '@/components/auth/TotpStepUpDialog.vue'
import CaptchaChallenge from '@/components/CaptchaChallenge.vue'
import { useClipboard } from '@/composables/useClipboard'
import { isStepUpCancelled, useStepUp } from '@/composables/useStepUp'
import { teamsAPI } from '@/api/teams'
import { userGroupsAPI } from '@/api/groups'
import { passkeyAPI } from '@/api/passkey'
import { useAppStore } from '@/stores/app'
import { useAuthStore } from '@/stores/auth'
import type { Group } from '@/types'
import type { TeamDetail, TeamMember, TeamInvitation, TeamAPIKey, TeamUsageLog, TeamUsageSummary, TeamWalletLedgerEntry, TeamVerification, TeamInviteType } from '@/types/teams'
import { extractTeamErrorMessage, formatTeamDateTime, formatTeamUsd, teamWalletReference } from '@/utils/teamFormat'

const { t } = useI18n()
const route = useRoute()
const router = useRouter()
const app = useAppStore()
const auth = useAuthStore()
const stepUp = useStepUp()
const { copyToClipboard: copy } = useClipboard()
const teamId = computed(() => typeof route.params.id === 'string' && /^\d+$/.test(route.params.id) ? Number(route.params.id) : 0)
const team = ref<TeamDetail>()
const manager = computed(() => team.value?.my_status === 'active' && ['owner', 'admin'].includes(team.value.my_role))
const owner = computed(() => manager.value && team.value?.my_role === 'owner')
const writable = computed(() => team.value?.my_status === 'active' && team.value.status === 'active')
const debtRepaymentLimit = computed(() => owner.value && team.value?.status === 'disabled' && (team.value.balance ?? 0) < 0 ? -(team.value.balance!) : undefined)
const publicSettings = computed(() => app.cachedPublicSettings)
const passkeyAvailable = computed(() => publicSettings.value?.passkey_enabled === true && passkeyAPI.isSupported())
const actionCaptcha = computed(() => {
  const settings = publicSettings.value
  if (settings?.tencent_captcha_enabled && settings.tencent_captcha_app_id) return 'tencent'
  if (settings?.aliyun_captcha_enabled && settings.aliyun_captcha_scene_id && settings.aliyun_captcha_prefix) return 'aliyun'
  return null
})
const captcha = ref<InstanceType<typeof CaptchaChallenge>>()
const allTabs = ['overview', 'members', 'keys', 'usage', 'billing', 'settings'] as const
type Tab = typeof allTabs[number]
const tabs = computed(() => allTabs.filter((item) => item !== 'billing' || manager.value))
const tab = computed<Tab>(() => allTabs.find(item => item === (route.params.section || route.query?.tab)) ?? 'overview')
const loading = ref(false)
const error = ref('')
const page = ref(1)
const pageSize = 20
const total = ref(0)
const members = ref<TeamMember[]>([])
const invites = ref<TeamInvitation[]>([])
const keys = ref<TeamAPIKey[]>([])
const usage = ref<TeamUsageLog[]>([])
const usageSummary = ref<TeamUsageSummary>()
const ledger = ref<TeamWalletLedgerEntry[]>([])
const startDate = ref('')
const endDate = ref('')
const model = ref('')
const usageFilters = ref({ start_date: undefined as string | undefined, end_date: undefined as string | undefined, model: undefined as string | undefined })
const cols = (columns: Record<string, string>) => Object.entries(columns).map(([key, label]) => ({ key, label: t(label) }))
const memberColumns = computed(() => cols({ username: 'teams.members.columns.member', role: 'teams.members.roleLabel', status: 'teams.members.statusLabel', quota: 'teams.members.quotaLimitLabel', actions: 'common.actions' }))
const inviteColumns = computed(() => cols({ invite_type: 'teams.invitations.typeLabel', invitee_email: 'teams.invitations.emailLabel', status: 'teams.fields.status', expires_at: 'teams.invitePage.expiresLabel', actions: 'common.actions' }))
const keyColumns = computed(() => cols({ name: 'teams.keys.nameLabel', key_prefix: 'teams.keys.columns.key', status: 'teams.keys.statusLabel', quota: 'teams.keys.quotaLabel', actions: 'common.actions' }))
const usageColumns = computed(() => cols({ created_at: 'teams.usage.columns.time', model: 'teams.usage.columns.model', user_id: 'teams.usage.columns.member', api_key_id: 'teams.usage.columns.apiKey', actual_cost: 'teams.usage.actualCost' }))
const breakdownColumns = computed(() => cols({ username: 'teams.members.columns.member', requests: 'teams.usage.totalRequests', actual_cost: 'teams.usage.actualCost' }))
const ledgerColumns = computed(() => cols({ created_at: 'teams.billing.columns.time', action: 'teams.billing.columns.action', amount: 'teams.billing.amountLabel', team_balance_after: 'teams.billing.columns.balanceAfter', note: 'teams.billing.noteLabel' }))

let loadSequence = 0
async function load() {
  const sequence = ++loadSequence
  const id = teamId.value
  const section = tab.value
  const current = () => sequence === loadSequence && id === teamId.value
  error.value = ''
  if (!Number.isSafeInteger(id) || id < 1) {
    error.value = t('teams.workspace.invalidId')
    loading.value = false
    return
  }
  const pagination = { page: page.value, page_size: pageSize }
  loading.value = true
  try {
    const detail = await teamsAPI.getTeamDetail(id)
    if (!current()) return
    team.value = detail
    total.value = 0
    if (section === 'billing' && !manager.value) {
      await router.replace(`/teams/${id}`)
      return
    }
    if (section === 'members') {
      const list = await teamsAPI.listMembers(id)
      if (!current()) return
      members.value = list
      if (manager.value) {
        const result = await teamsAPI.listTeamInvitations(id, pagination)
        if (!current()) return
        invites.value = result.items ?? []
        total.value = result.total
      }
    } else if (section === 'keys') {
      const [result, teamMembers] = await Promise.all([
        teamsAPI.listTeamAPIKeys(id, pagination),
        team.value.my_role === 'admin' ? teamsAPI.listMembers(id) : [],
      ])
      if (!current()) return
      members.value = teamMembers
      keys.value = result.items ?? []
      total.value = result.total
    } else if (section === 'usage') {
      const { start_date, end_date } = usageFilters.value
      const [logs, summary] = await Promise.all([teamsAPI.getTeamUsage(id, { ...pagination, ...usageFilters.value }), teamsAPI.getTeamUsageSummary(id, { start_date, end_date })])
      if (!current()) return
      usage.value = logs.items ?? []
      total.value = logs.total
      usageSummary.value = summary
    } else if (section === 'billing' && manager.value) {
      const result = await teamsAPI.listWalletLedger(id, pagination)
      if (!current()) return
      ledger.value = result.items ?? []
      total.value = result.total
    }
  } catch (err) {
    if (current()) error.value = extractTeamErrorMessage(err, t('teams.workspace.loadFailed'))
  } finally {
    if (current()) loading.value = false
  }
}

function changePage(value: number) {
  page.value = value
  void load()
}
function applyUsage() {
  usageFilters.value = { start_date: startDate.value || undefined, end_date: endDate.value || undefined, model: model.value || undefined }
  changePage(1)
}
function canManageMember(member: TeamMember) {
  return writable.value && manager.value && member.user_id !== auth.user?.id && member.status !== 'removed' && (member.role === 'member' || (owner.value && member.role === 'admin'))
}
function canManageKey(key: TeamAPIKey) {
  if (!writable.value) return false
  if (key.user_id === auth.user?.id) return manager.value || team.value?.allow_member_key_creation
  if (owner.value) return true
  return manager.value && members.value.some(member => member.user_id === key.user_id && member.role === 'member' && member.status === 'active')
}

type Action = 'leave' | 'deposit' | 'withdraw' | 'dissolve' | 'transfer' | 'member' | 'invite' | 'key' | 'rotate' | 'settings' | 'confirm'
const action = ref<Action>()
const busy = ref(false)
const dialogLoading = ref(false)
const actionError = ref('')
const method = ref<TeamVerification['method']>('password')
const proof = ref('')
const groups = ref<Group[]>([])
const receipt = ref<{ title: string; hint: string; value: string } | null>(null)
const confirmation = ref<{ message: string; execute: () => Promise<unknown> }>()
const form = reactive({ name: '', amount: 0, note: '', target: 0, quota: 0, role: 'member' as 'admin' | 'member', memberStatus: 'active' as 'active' | 'suspended', inviteType: 'link' as TeamInviteType, email: '', maxUses: 1, hours: 48, group: null as number | null, keyStatus: '' as '' | 'active' | 'inactive', maxMembers: 1, maxKeys: 1, daily: '' as number | '', monthly: '' as number | '', reference: '', allowMemberKeys: false })
const dialogTitles: Record<Action, string> = { leave: 'teams.settings.leaveTitle', deposit: 'teams.billing.depositTitle', withdraw: 'teams.billing.withdrawTitle', dissolve: 'teams.settings.dissolveTitle', transfer: 'teams.settings.transferTitle', member: 'teams.members.title', invite: 'teams.invitations.createDialogTitle', key: 'teams.keys.createDialogTitle', rotate: 'teams.keys.regenerateTitle', settings: 'teams.settings.profileTitle', confirm: 'common.confirm' }
const dialogTitle = computed(() => action.value ? t(action.value === 'key' && form.target ? 'teams.keys.editDialogTitle' : dialogTitles[action.value]) : '')
const sensitive = computed(() => Boolean(action.value && (['deposit', 'withdraw', 'dissolve', 'transfer', 'rotate'].includes(action.value) || action.value === 'key' && !form.target)))

function close() {
  if (busy.value) return
  action.value = undefined
  proof.value = ''
  confirmation.value = undefined
}

function canOpen(value: Action) {
  if (writable.value) return true
  if (team.value?.my_status !== 'active') return false
  if (value === 'leave') return !owner.value
  if (value === 'dissolve' || value === 'withdraw') return owner.value
  return value === 'deposit' && debtRepaymentLimit.value !== undefined
}

async function open(value: Action, row?: TeamMember | TeamAPIKey) {
  const detail = team.value
  if (!detail || busy.value || !canOpen(value)) return
  const member = row && 'role' in row ? row : undefined
  const key = row && 'name' in row ? row : undefined
  Object.assign(form, { name: key?.name ?? (value === 'settings' ? detail.name : ''), amount: 0, note: value === 'settings' ? detail.description : '', target: member?.user_id ?? key?.id ?? 0, quota: member?.quota_limit ?? key?.quota ?? 0, role: member?.role === 'admin' ? 'admin' : 'member', memberStatus: member?.status === 'suspended' ? 'suspended' : 'active', inviteType: 'link', email: '', maxUses: 1, hours: 48, group: key?.group_id ?? null, keyStatus: '', maxMembers: detail.max_members, maxKeys: detail.max_api_keys, allowMemberKeys: detail.allow_member_key_creation, daily: detail.daily_limit_usd ?? '', monthly: detail.monthly_limit_usd ?? '', reference: ['deposit', 'withdraw'].includes(value) ? teamWalletReference(detail.id) : '' })
  proof.value = ''
  method.value = 'password'
  actionError.value = ''
  action.value = value
  const id = teamId.value
  dialogLoading.value = false
  if ((value === 'key' && !key) || value === 'transfer') {
    dialogLoading.value = true
    try {
      if (value === 'key') {
        const result = await userGroupsAPI.getAvailable()
        if (teamId.value === id && action.value === value) groups.value = result.filter((group) => group.status === 'active' && group.subscription_type === 'standard')
      } else {
        const result = await teamsAPI.listMembers(id)
        if (teamId.value === id && action.value === value) members.value = result
      }
    } catch (err) {
      if (teamId.value === id && action.value === value) actionError.value = extractTeamErrorMessage(err, t('teams.workspace.loadFailed'))
    } finally {
      if (teamId.value === id && action.value === value) dialogLoading.value = false
    }
  }
}

function confirmAction(message: string, execute: () => Promise<unknown>) {
  if (busy.value || !writable.value) return
  confirmation.value = { message, execute }
  void open('confirm')
}

async function submit() {
  const currentAction = action.value
  const id = teamId.value
  if (!currentAction || busy.value || dialogLoading.value || !canOpen(currentAction)) return
  if (sensitive.value && method.value === 'password' && !proof.value) return
  if (sensitive.value && method.value === 'totp' && !/^\d{6}$/.test(proof.value)) return
  if (currentAction === 'transfer' && !form.target) return
  if (currentAction === 'key' && (!form.name || (!form.target && !form.group))) return
  if ((currentAction === 'deposit' || currentAction === 'withdraw') && (!Number.isFinite(form.amount) || form.amount <= 0)) return
  busy.value = true
  actionError.value = ''
  const data = { ...form }
  const pendingConfirmation = confirmation.value
  const verificationMethod = method.value
  const code = proof.value
  const active = () => teamId.value === id && action.value === currentAction
  try {
    let verification: TeamVerification | undefined
    if (sensitive.value) {
      if (verificationMethod === 'password') verification = { method: 'password', password: code }
      else if (verificationMethod === 'totp') verification = { method: 'totp', totp_code: code }
      else {
        const captchaMode = actionCaptcha.value
        const captchaResult = captchaMode ? await captcha.value?.verifyAction() : undefined
        if (captchaMode && !captchaResult) {
          actionError.value = t('teams.security.captchaRequired')
          return
        }
        if (!active()) return
        verification = await passkeyAPI.teamVerification(captchaResult
          ? captchaMode === 'tencent'
            ? { tencent_captcha_ticket: captchaResult.token, tencent_captcha_randstr: captchaResult.randstr }
            : { turnstile_token: captchaResult.token }
          : undefined)
      }
    }
    if (!active()) return
    switch (currentAction) {
      case 'leave':
        await teamsAPI.leaveTeam(id)
        if (active()) await router.push('/teams')
        break
      case 'deposit':
      case 'withdraw': {
        const transfer = currentAction === 'deposit' ? teamsAPI.depositToTeam : teamsAPI.withdrawFromTeam
        await stepUp.run(() => transfer(id, { amount: data.amount, note: data.note, ref_id: data.reference, verification }))
        void auth.refreshUser().catch(() => {})
        break
      }
      case 'dissolve':
        await stepUp.run(() => teamsAPI.dissolveTeam(id, { verification }))
        void auth.refreshUser().catch(() => {})
        if (active()) await router.push('/teams')
        break
      case 'transfer':
        await stepUp.run(() => teamsAPI.transferOwnership(id, { target_user_id: data.target, verification }))
        break
      case 'member':
        await teamsAPI.updateMember(id, data.target, { role: owner.value ? data.role : undefined, status: data.memberStatus, quota_limit: data.quota })
        break
      case 'invite': {
        const result = await teamsAPI.createInvitation(id, { invite_type: data.inviteType, invitee_email: data.inviteType === 'direct' ? data.email : undefined, role: data.role, max_uses: data.inviteType === 'link' ? data.maxUses : 1, expires_in_hours: data.hours })
        if (active() && result.token) receipt.value = { title: t('teams.invitations.createdTitle'), hint: t('teams.invitations.createdOnceHint'), value: `${window.location.origin}/teams/invite/${encodeURIComponent(result.token)}` }
        break
      }
      case 'key':
      case 'rotate': {
        const result = currentAction === 'rotate'
          ? await stepUp.run(() => teamsAPI.updateTeamAPIKey(id, data.target, { regenerate_key: true, verification }))
          : data.target
            ? await teamsAPI.updateTeamAPIKey(id, data.target, { name: data.name, quota: data.quota, status: data.keyStatus || undefined })
            : await stepUp.run(() => teamsAPI.createTeamAPIKey(id, { name: data.name, quota: data.quota, group_id: data.group!, verification }))
        if (active() && result.key) receipt.value = { title: t('teams.keys.nameLabel') + ` · ${result.name}`, hint: t('teams.keys.secretHint'), value: result.key }
        break
      }
      case 'settings':
        await teamsAPI.updateTeam(id, { name: data.name, description: data.note, max_members: data.maxMembers, max_api_keys: data.maxKeys, allow_member_key_creation: data.allowMemberKeys, daily_limit_usd: typeof data.daily === 'number' ? data.daily : undefined, clear_daily_limit: data.daily === '', monthly_limit_usd: typeof data.monthly === 'number' ? data.monthly : undefined, clear_monthly_limit: data.monthly === '' })
        break
      case 'confirm':
        await pendingConfirmation?.execute()
        break
    }
    if (active()) {
      proof.value = ''
      action.value = undefined
      await load()
    }
  } catch (err) {
    if (active() && !isStepUpCancelled(err)) actionError.value = extractTeamErrorMessage(err, t('teams.workspace.actionFailed'))
  } finally {
    if (active()) proof.value = ''
    busy.value = false
  }
}

watch([teamId, tab, () => auth.user?.id], () => {
  stepUp.onCancel()
  team.value = undefined
  receipt.value = null
  confirmation.value = undefined
  startDate.value = ''
  endDate.value = ''
  model.value = ''
  usageFilters.value = { start_date: undefined, end_date: undefined, model: undefined }
  page.value = 1
  total.value = 0
  members.value = []
  invites.value = []
  keys.value = []
  usage.value = []
  usageSummary.value = undefined
  ledger.value = []
  groups.value = []
  action.value = undefined
  proof.value = ''
  void load()
}, { immediate: true })
onUnmounted(() => { ++loadSequence; stepUp.onCancel(); action.value = undefined; proof.value = '' })
</script>
