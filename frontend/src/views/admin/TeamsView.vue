<template>
  <AppLayout>
    <TablePageLayout>
      <template #filters>
        <form class="card flex flex-wrap items-end gap-3 p-4 sm:p-6" @submit.prevent="search">
          <div class="w-full">
            <h1 class="text-2xl font-semibold">{{ t('admin.teams.title') }}</h1>
            <p class="mt-1 text-sm text-gray-500 dark:text-gray-400">{{ t('admin.teams.description') }}</p>
          </div>
          <input v-model.trim="filters.search" class="input w-auto" type="search" :aria-label="t('common.search')" :placeholder="t('admin.teams.filters.searchPlaceholder')" />
          <select v-model="filters.status" class="input w-auto" :aria-label="t('admin.teams.fields.status')">
            <option value="">{{ t('admin.teams.filters.allStatus') }}</option>
            <option value="active">{{ t('admin.teams.status.active') }}</option>
            <option value="disabled">{{ t('admin.teams.status.disabled') }}</option>
          </select>
          <label class="flex items-center gap-2 self-center text-sm"><input v-model="filters.include_deleted" type="checkbox" />{{ t('admin.teams.filters.includeDeleted') }}</label>
          <button type="submit" class="btn btn-primary">{{ t('common.search') }}</button>
          <p v-if="error" class="w-full text-sm text-red-600 dark:text-red-400" role="alert">{{ error }}</p>
        </form>
      </template>
      <template #table>
        <DataTable :columns="columns" :data="items" :loading="loading" row-key="id">
          <template #cell-name="{ row }"><strong>{{ row.name }}</strong><span class="ml-2 text-xs text-gray-500">#{{ row.id }}</span></template>
          <template #cell-owner="{ row }">{{ row.owner_username || row.owner_email || `#${row.owner_user_id}` }}</template>
          <template #cell-balance="{ value }">{{ formatTeamUsd(value) }}</template>
          <template #cell-status="{ row }">{{ t(row.deleted_at ? 'admin.teams.badges.deleted' : `admin.teams.status.${row.status}`) }}</template>
          <template #cell-actions="{ row }">
            <div class="flex flex-wrap gap-2">
              <button type="button" class="btn btn-secondary btn-sm" @click="openDetail(row)">{{ t('admin.teams.actions.detail') }}</button>
              <button v-if="!row.deleted_at" type="button" class="btn btn-secondary btn-sm" @click="openAction('balance', row)">{{ t('admin.teams.actions.adjustBalance') }}</button>
              <button v-if="!row.deleted_at" type="button" class="btn btn-secondary btn-sm" @click="openAction('status', row)">{{ t(row.status === 'active' ? 'admin.teams.actions.disable' : 'admin.teams.actions.enable') }}</button>
              <button v-if="!row.deleted_at" type="button" class="btn btn-danger btn-sm" @click="openAction('dissolve', row)">{{ t('admin.teams.actions.dissolve') }}</button>
            </div>
          </template>
          <template #empty><EmptyState :title="t('admin.teams.empty.title')" :description="t('admin.teams.empty.description')" /></template>
        </DataTable>
      </template>
      <template #pagination>
        <Pagination v-if="total" :total="total" :page="page" :page-size="pageSize" @update:page="changePage" @update:page-size="changePageSize" />
      </template>
    </TablePageLayout>
    <BaseDialog :show="!!selected" :title="selected?.name || t('admin.teams.detail.title')" width="extra-wide" @close="closeDetail">
      <div class="space-y-4">
        <nav class="flex flex-wrap gap-1 border-b border-gray-200 dark:border-dark-700" :aria-label="t('admin.teams.detail.tabsLabel')">
          <button v-for="item in tabs" :key="item" type="button" class="btn btn-ghost" :class="{ 'text-primary-600 dark:text-primary-400': tab === item }" :aria-current="tab === item ? 'page' : undefined" @click="selectTab(item)">{{ t(`admin.teams.detail.tabs.${item}`) }}</button>
        </nav>
        <p v-if="detailLoading" role="status">{{ t('common.loading') }}</p>
        <p v-if="detailError" role="alert" class="text-red-600 dark:text-red-400">{{ detailError }}</p>
        <DataTable v-if="tab === 'members' && detail" :columns="memberColumns" :data="detail.members || []" row-key="id">
          <template #cell-role="{ value }">{{ t(`teams.roles.${value}`) }}</template>
          <template #cell-status="{ value }">{{ t(`teams.memberStatus.${value}`) }}</template>
          <template #cell-actions="{ row }"><button v-if="selected && !detail.team.deleted_at && row.role !== 'owner' && row.status !== 'removed'" type="button" class="btn btn-danger btn-sm" @click="openAction('remove', selected, row)">{{ t('admin.teams.detail.removeMember') }}</button></template>
        </DataTable>
        <template v-if="tab === 'usage'">
          <form class="flex flex-wrap items-end gap-2" @submit.prevent="changeDetailPage(1)">
            <label><span class="input-label">{{ t('teams.usage.startDate') }}</span><input v-model="startDate" type="date" class="input" :max="endDate || undefined" /></label>
            <label><span class="input-label">{{ t('teams.usage.endDate') }}</span><input v-model="endDate" type="date" class="input" :min="startDate || undefined" /></label>
            <button type="submit" class="btn btn-primary">{{ t('common.search') }}</button>
          </form>
          <p v-if="summary" class="text-sm">{{ t('teams.usage.requestsCount', { count: summary.requests }) }} · {{ t('teams.usage.actualCost') }} {{ formatTeamUsd(summary.actual_cost) }}</p>
          <DataTable :columns="usageColumns" :data="usage" :loading="detailLoading" row-key="id">
            <template #cell-created_at="{ value }">{{ formatTeamDateTime(value) }}</template>
            <template #cell-actual_cost="{ value }">{{ formatTeamUsd(value, 4) }}</template>
          </DataTable>
        </template>
        <DataTable v-if="tab === 'ledger'" :columns="ledgerColumns" :data="ledger" :loading="detailLoading" row-key="id">
          <template #cell-action="{ value }">{{ t(`teams.ledgerActions.${value}`) }}</template>
          <template #cell-created_at="{ value }">{{ formatTeamDateTime(value) }}</template>
          <template #cell-amount="{ value }">{{ formatTeamUsd(value) }}</template>
          <template #cell-team_balance_after="{ value }">{{ formatTeamUsd(value) }}</template>
        </DataTable>
        <Pagination v-if="detailTotal > detailPageSize && (tab === 'usage' || tab === 'ledger')" :total="detailTotal" :page="detailPage" :page-size="detailPageSize" :show-page-size-selector="false" @update:page="changeDetailPage" />
        <form v-if="tab === 'settings' && detail && selected" class="space-y-4" @submit.prevent="saveSettings">
          <p v-if="detail.team.deleted_at">{{ t('admin.teams.detail.deletedReadOnly') }}</p>
          <fieldset class="space-y-3" :disabled="!!detail.team.deleted_at || busy">
            <label class="block"><span class="input-label">{{ t('teams.fields.name') }}</span><input v-model.trim="settings.name" class="input" required maxlength="100" /></label>
            <label class="block"><span class="input-label">{{ t('teams.fields.description') }}</span><textarea v-model.trim="settings.description" class="input" maxlength="1000" /></label>
            <div class="grid gap-3 sm:grid-cols-2">
              <label><span class="input-label">{{ t('teams.fields.maxMembers') }}</span><input v-model.number="settings.max_members" type="number" min="1" class="input" required /></label>
              <label><span class="input-label">{{ t('teams.fields.maxApiKeys') }}</span><input v-model.number="settings.max_api_keys" type="number" min="1" class="input" required /></label>
              <label><span class="input-label">{{ t('teams.fields.dailyLimitUsd') }}</span><input v-model.number="settings.daily" type="number" min="0" step="any" class="input" /></label>
              <label><span class="input-label">{{ t('teams.fields.monthlyLimitUsd') }}</span><input v-model.number="settings.monthly" type="number" min="0" step="any" class="input" /></label>
            </div>
            <label class="flex items-center gap-2 text-sm"><input v-model="settings.allow_member_key_creation" type="checkbox" />{{ t('teams.fields.allowMemberKeyCreation') }}</label>
            <button type="submit" class="btn btn-primary">{{ t('admin.teams.detail.saveSettings') }}</button>
          </fieldset>
        </form>
      </div>
    </BaseDialog>
    <BaseDialog :show="!!action" :title="actionTitle" @close="closeAction">
      <form class="space-y-4" @submit.prevent="submitAction">
        <p v-if="action === 'balance'" class="text-sm">{{ t('admin.teams.balanceDialog.amountHint') }}</p>
        <template v-if="action === 'balance'">
          <label class="block"><span class="input-label">{{ t('admin.teams.balanceDialog.amountLabel') }}</span><input v-model.number="amount" type="number" step="any" required class="input" /></label>
          <label class="block"><span class="input-label">{{ t('admin.teams.balanceDialog.noteLabel') }}</span><input v-model.trim="note" class="input" maxlength="500" /></label>
        </template>
        <p v-else>{{ actionMessage }}</p>
        <p v-if="actionError" role="alert" class="text-sm text-red-600 dark:text-red-400">{{ actionError }}</p>
        <div class="flex justify-end gap-2">
          <button type="button" class="btn btn-secondary" :disabled="busy" @click="closeAction">{{ t('common.cancel') }}</button>
          <button type="submit" :class="['btn', action === 'dissolve' || action === 'remove' ? 'btn-danger' : 'btn-primary']" :disabled="busy">{{ t(action === 'balance' ? 'admin.teams.balanceDialog.submit' : 'common.confirm') }}</button>
        </div>
      </form>
    </BaseDialog>
    <TotpStepUpDialog :controller="stepUp" />
  </AppLayout>
</template>

<script setup lang="ts">
import { computed, onUnmounted, reactive, ref, watch } from 'vue'
import { useI18n } from 'vue-i18n'
import { useRoute } from 'vue-router'
import AppLayout from '@/components/layout/AppLayout.vue'
import TablePageLayout from '@/components/layout/TablePageLayout.vue'
import BaseDialog from '@/components/common/BaseDialog.vue'
import DataTable from '@/components/common/DataTable.vue'
import EmptyState from '@/components/common/EmptyState.vue'
import Pagination from '@/components/common/Pagination.vue'
import TotpStepUpDialog from '@/components/auth/TotpStepUpDialog.vue'
import { isStepUpCancelled, useStepUp } from '@/composables/useStepUp'
import { adminTeamsAPI } from '@/api/admin/teams'
import { useAppStore } from '@/stores/app'
import type { AdminTeamUsageLog, TeamAdminDetail, TeamAdminListFilters, TeamAdminListItem, TeamMember, TeamUsageSummary, TeamWalletLedgerEntry } from '@/types/teams'
import { extractTeamErrorMessage, formatTeamDateTime, formatTeamUsd, teamWalletReference } from '@/utils/teamFormat'

const { t } = useI18n()
const route = useRoute()
const app = useAppStore()
const stepUp = useStepUp()
const filters = reactive({ search: '', status: '' as NonNullable<TeamAdminListFilters['status']>, include_deleted: false })
const page = ref(1)
const total = ref(0)
const pageSize = ref(20)
const items = ref<TeamAdminListItem[]>([])
const loading = ref(false)
const error = ref('')
const columnsFor = (fields: Record<string, string>) => Object.entries(fields).map(([key, label]) => ({ key, label: t(label) }))
const columns = computed(() => columnsFor({ name: 'admin.teams.columns.team', owner: 'admin.teams.columns.owner', member_count: 'admin.teams.columns.members', api_key_count: 'admin.teams.columns.keys', balance: 'admin.teams.columns.balance', status: 'admin.teams.columns.status', actions: 'common.actions' }))
const memberColumns = computed(() => columnsFor({ username: 'admin.teams.detail.columns.member', email: 'admin.users.email', role: 'admin.teams.detail.columns.role', status: 'admin.teams.detail.columns.status', actions: 'common.actions' }))
const usageColumns = computed(() => columnsFor({ created_at: 'admin.teams.detail.columns.time', model: 'admin.teams.detail.columns.model', user_id: 'admin.teams.detail.columns.member', actual_cost: 'admin.teams.detail.columns.cost' }))
const ledgerColumns = computed(() => columnsFor({ created_at: 'admin.teams.detail.columns.time', action: 'admin.teams.detail.columns.action', amount: 'admin.teams.detail.columns.amount', team_balance_after: 'admin.teams.detail.columns.balanceAfter', note: 'admin.teams.detail.columns.note' }))
const ownerFilter = computed(() => {
  const ownerId = Number(route.query.owner_user_id)
  return Number.isSafeInteger(ownerId) && ownerId > 0 ? ownerId : undefined
})
let listSequence = 0
async function load() {
  const sequence = ++listSequence
  loading.value = true
  error.value = ''
  try {
    const result = await stepUp.run(() => adminTeamsAPI.list({ ...filters, owner_user_id: ownerFilter.value, page: page.value, page_size: pageSize.value }))
    if (sequence !== listSequence) return
    items.value = result.items ?? []
    total.value = result.total
  } catch (err) {
    if (sequence === listSequence && !isStepUpCancelled(err)) error.value = extractTeamErrorMessage(err, t('admin.teams.states.loadFailed'))
  } finally {
    if (sequence === listSequence) loading.value = false
  }
}
function search() { page.value = 1; void load() }
function changePage(value: number) { page.value = value; void load() }
function changePageSize(value: number) { pageSize.value = value; search() }

const tabs = ['members', 'usage', 'ledger', 'settings'] as const
type Tab = typeof tabs[number]
const tab = ref<Tab>('members')
const selected = ref<TeamAdminListItem>()
const detail = ref<TeamAdminDetail>()
const detailError = ref('')
const detailLoading = ref(false)
const detailPage = ref(1)
const detailTotal = ref(0)
const detailPageSize = 20
const summary = ref<TeamUsageSummary>()
const usage = ref<AdminTeamUsageLog[]>([])
const ledger = ref<TeamWalletLedgerEntry[]>([])
const startDate = ref('')
const endDate = ref('')
const settings = reactive({ name: '', description: '', max_members: 1, max_api_keys: 1, allow_member_key_creation: false, daily: '' as number | '', monthly: '' as number | '' })
let detailSequence = 0

function initializeSettings(team: TeamAdminDetail['team']) {
  const { name, description, max_members, max_api_keys, allow_member_key_creation } = team
  Object.assign(settings, { name, description, max_members, max_api_keys, allow_member_key_creation, daily: team.daily_limit_usd ?? '', monthly: team.monthly_limit_usd ?? '' })
}

async function loadDetail() {
  const id = selected.value?.id
  if (!id) return
  const sequence = ++detailSequence
  const current = () => sequence === detailSequence && selected.value?.id === id
  const section = tab.value
  const paging = { page: detailPage.value, page_size: detailPageSize }
  detailLoading.value = true
  detailError.value = ''
  try {
    if (section === 'usage') {
      const dates = { start_date: startDate.value || undefined, end_date: endDate.value || undefined }
      const [items, totals] = await stepUp.run(() => Promise.all([
        adminTeamsAPI.listUsage(id, { ...dates, ...paging }),
        adminTeamsAPI.getUsageSummary(id, dates),
      ]))
      if (!current()) return
      usage.value = items.items ?? []
      detailTotal.value = items.total
      summary.value = totals
    } else if (section === 'ledger') {
      const entries = await stepUp.run(() => adminTeamsAPI.listLedger(id, paging))
      if (!current()) return
      ledger.value = entries.items ?? []
      detailTotal.value = entries.total
    } else {
      const result = await stepUp.run(() => adminTeamsAPI.getById(id))
      if (!current()) return
      detail.value = result
      initializeSettings(result.team)
    }
  } catch (err) {
    if (current() && !isStepUpCancelled(err)) detailError.value = extractTeamErrorMessage(err, t('admin.teams.detail.loadFailed'))
  } finally {
    if (current()) detailLoading.value = false
  }
}
function openDetail(row: TeamAdminListItem) {
  selected.value = row
  detail.value = undefined
  summary.value = undefined
  usage.value = []
  ledger.value = []
  startDate.value = ''
  endDate.value = ''
  selectTab('members')
}
function closeDetail() { selected.value = undefined; ++detailSequence }
function selectTab(value: Tab) { tab.value = value; detailTotal.value = 0; changeDetailPage(1) }
function changeDetailPage(value: number) { detailPage.value = value; void loadDetail() }

const busy = ref(false)
const action = ref<'balance' | 'dissolve' | 'status' | 'remove'>()
const target = ref<TeamAdminListItem>()
const member = ref<TeamMember>()
const amount = ref(0)
const note = ref('')
const reference = ref('')
const actionError = ref('')
const statusAction = computed(() => target.value?.status === 'active' ? 'disable' : 'enable')
const actionTitle = computed(() => action.value === 'status' ? t(`admin.teams.statusDialog.${statusAction.value}Title`) : action.value ? t(`admin.teams.${action.value === 'remove' ? 'removeMember' : action.value}Dialog.title`) : '')
const actionMessage = computed(() => {
  const row = target.value
  if (!row) return ''
  if (action.value === 'dissolve') return t('admin.teams.dissolveDialog.message', { name: row.name, balance: formatTeamUsd(row.balance) })
  if (action.value === 'remove') return t('admin.teams.removeMemberDialog.message', { name: member.value?.username || member.value?.email })
  return t(`admin.teams.statusDialog.${statusAction.value}Message`, { name: row.name })
})

function openAction(value: NonNullable<typeof action.value>, row: TeamAdminListItem, targetMember?: TeamMember) {
  if (busy.value || row.deleted_at) return
  target.value = row
  member.value = targetMember
  amount.value = 0
  note.value = ''
  reference.value = value === 'balance' ? teamWalletReference(row.id) : ''
  actionError.value = ''
  action.value = value
}
function closeAction() { if (!busy.value) action.value = undefined }

async function submitAction() {
  const operation = action.value
  const row = target.value
  const targetMember = member.value
  if (!operation || !row || busy.value) return
  if (operation === 'balance' && (!Number.isFinite(amount.value) || amount.value === 0)) {
    actionError.value = t('admin.teams.validation.amountNonZero')
    return
  }
  const adjustment = { amount: amount.value, note: note.value, ref_id: reference.value }
  busy.value = true
  actionError.value = ''
  try {
    let refunded = 0
    await stepUp.run(async () => {
      if (operation === 'balance') await adminTeamsAPI.adjustBalance(row.id, adjustment)
      else if (operation === 'dissolve') refunded = (await adminTeamsAPI.dissolve(row.id)).refunded_amount
      else if (operation === 'status') await adminTeamsAPI.setStatus(row.id, row.status === 'active' ? 'disabled' : 'active')
      else if (targetMember) await adminTeamsAPI.removeMember(row.id, targetMember.user_id)
    })
    action.value = undefined
    app.showSuccess(t(operation === 'balance' ? 'admin.teams.messages.balanceAdjusted' : operation === 'remove' ? 'admin.teams.messages.memberRemoved' : operation === 'status' ? 'admin.teams.messages.statusUpdated' : 'admin.teams.messages.dissolved', { refunded: formatTeamUsd(refunded) }))
    if (selected.value?.id === row.id) {
      if (operation === 'dissolve') closeDetail()
      else void loadDetail()
    }
    void load()
  } catch (err) {
    if (!isStepUpCancelled(err)) actionError.value = extractTeamErrorMessage(err, t('admin.teams.actionFailed'))
  } finally {
    busy.value = false
  }
}

async function saveSettings() {
  const id = selected.value?.id
  if (!id || detail.value?.team.deleted_at || !settings.name || busy.value) return
  busy.value = true
  detailError.value = ''
  const { daily, monthly, ...profile } = settings
  const payload = { ...profile, clear_daily_limit: daily === '', daily_limit_usd: daily === '' ? undefined : daily, clear_monthly_limit: monthly === '', monthly_limit_usd: monthly === '' ? undefined : monthly }
  try {
    const updated = await stepUp.run(() => adminTeamsAPI.update(id, payload))
    if (selected.value?.id === id && tab.value === 'settings') initializeSettings(updated)
    app.showSuccess(t('admin.teams.messages.settingsSaved'))
    void load()
  } catch (err) {
    if (selected.value?.id === id && !isStepUpCancelled(err)) detailError.value = extractTeamErrorMessage(err, t('admin.teams.messages.settingsFailed'))
  } finally {
    busy.value = false
  }
}

watch(ownerFilter, search, { immediate: true })
onUnmounted(() => { ++listSequence; ++detailSequence; stepUp.onCancel() })
</script>
