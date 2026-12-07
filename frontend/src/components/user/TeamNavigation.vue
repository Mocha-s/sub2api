<template>
  <label v-if="enabled && scoped && teams.myTeams.length" class="flex items-center gap-2 text-sm">
    {{ t('teams.adapters.scopeLabel') }}
    <select class="input w-auto max-w-full" :value="teamId || ''" @change="switchScope">
      <option value="">{{ t('teams.adapters.scopePersonal') }}</option>
      <option v-for="team in teams.myTeams" :key="team.id" :value="team.id">{{ t('teams.adapters.scopeTeamOption', { name: team.name }) }}</option>
    </select>
  </label>
  <div v-else-if="enabled && section === 'billing' && billingTeam" class="card flex flex-wrap items-center justify-between gap-3 p-4 text-sm">
    <p>{{ t('teams.adapters.fundTeamHint') }}</p>
    <RouterLink class="btn btn-secondary btn-sm" :to="`/teams/${billingTeam.id}/billing`">{{ t('teams.adapters.goToTeamBilling') }}</RouterLink>
  </div>
  <div v-else-if="enabled && section === 'dashboard' && (teams.pendingInvitesCount || teams.activeTeam)" class="card flex flex-wrap items-center justify-between gap-3 p-4 text-sm">
    <p v-if="teams.pendingInvitesCount">{{ t('teams.adapters.dashboardPendingInvites', { count: teams.pendingInvitesCount }, teams.pendingInvitesCount) }}</p>
    <p v-else>{{ t('teams.adapters.dashboardTeamSummary', { count: teams.myTeams.length, name: teams.activeTeam?.name }, teams.myTeams.length) }}</p>
    <RouterLink class="btn btn-secondary btn-sm" to="/teams">{{ t('teams.adapters.openTeams') }}</RouterLink>
  </div>
</template>

<script setup lang="ts">
import { computed, watch } from 'vue'
import { useI18n } from 'vue-i18n'
import { useRouter } from 'vue-router'
import { useAuthStore } from '@/stores/auth'
import { useTeamsStore } from '@/stores/teams'

const props = defineProps<{ section: 'keys' | 'usage' | 'billing' | 'dashboard'; teamId?: number }>()
const { t } = useI18n()
const router = useRouter()
const auth = useAuthStore()
const teams = useTeamsStore()
const enabled = computed(() => !!auth.user?.id && !auth.isSimpleMode)
const scoped = computed(() => props.section === 'keys' || props.section === 'usage')
const billingTeam = computed(() => teams.myTeams.find(team => team.my_status === 'active' && team.status === 'active' && (team.my_role === 'owner' || team.my_role === 'admin')))

watch([enabled, () => auth.user?.id], () => {
  if (!enabled.value) return
  void teams.fetchMyTeams(true).catch(() => {})
  if (props.section === 'dashboard') void teams.fetchMyInvitations().catch(() => {})
}, { immediate: true })

function switchScope(event: Event) {
  const id = (event.target as HTMLSelectElement).value
  void router.push(id ? `/teams/${id}/${props.section}` : `/${props.section}`)
}
</script>
