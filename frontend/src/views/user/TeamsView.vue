<template>
  <AppLayout>
    <div class="space-y-6">
      <header class="flex flex-wrap items-start justify-between gap-4">
        <div>
          <h1 class="text-2xl font-semibold">{{ t('teams.title') }}</h1>
          <p class="mt-1 text-sm text-gray-500 dark:text-gray-400">{{ t('teams.description') }}</p>
        </div>
        <button type="button" class="btn btn-primary" @click="openCreate">{{ t('teams.actions.createTeam') }}</button>
      </header>
      <p v-if="loading" role="status">{{ t('common.loading') }}</p>
      <div v-if="error" class="card space-y-2 p-4">
        <p role="alert" class="text-red-600 dark:text-red-400">{{ error }}</p>
        <button type="button" class="btn btn-secondary" @click="load">{{ t('common.refresh') }}</button>
      </div>
      <section v-if="pending.length" class="card space-y-3 p-4 sm:p-6">
        <h2 class="text-lg font-semibold">{{ t('teams.invitationsInbox.title') }}</h2>
        <div v-for="invite in pending" :key="invite.id" class="flex flex-wrap items-center justify-between gap-3 border-t border-gray-100 pt-3 dark:border-dark-700">
          <div>
            <p class="font-medium">{{ invite.team_name || t('teams.fallbackName', { id: invite.team_id }) }}</p>
            <p class="text-sm text-gray-500 dark:text-gray-400">{{ t('teams.invitationsInbox.expiresAt', { time: formatTeamDateTime(invite.expires_at) }) }}</p>
          </div>
          <div class="flex gap-2">
            <button type="button" class="btn btn-secondary" :disabled="working" @click="respond(invite, false)">{{ t('teams.invitationsInbox.decline') }}</button>
            <button type="button" class="btn btn-primary" :disabled="working" @click="respond(invite, true)">{{ t('teams.invitationsInbox.accept') }}</button>
          </div>
        </div>
      </section>
      <div class="grid gap-4 sm:grid-cols-2 xl:grid-cols-3">
        <article v-for="team in items" :key="team.id" class="card flex flex-col gap-4 p-5">
          <div>
            <h2 class="break-words text-lg font-semibold">{{ team.name }}</h2>
            <p class="text-sm text-gray-500 dark:text-gray-400">{{ t(`teams.roles.${team.my_role}`) }} · {{ t(`teams.status.${team.status}`) }}</p>
            <p v-if="team.description" class="mt-2 whitespace-pre-wrap break-words text-sm">{{ team.description }}</p>
          </div>
          <dl class="grid grid-cols-2 gap-3 text-sm">
            <div><dt class="text-gray-500 dark:text-gray-400">{{ t('teams.cards.members') }}</dt><dd>{{ team.member_count }}</dd></div>
            <div v-if="team.balance != null"><dt class="text-gray-500 dark:text-gray-400">{{ t('teams.cards.balance') }}</dt><dd>{{ formatTeamUsd(team.balance) }}</dd></div>
          </dl>
          <RouterLink class="btn btn-secondary mt-auto self-start" :to="`/teams/${team.id}`">{{ t('teams.actions.openWorkspace') }}</RouterLink>
        </article>
      </div>
      <EmptyState v-if="!loading && !error && !items.length" :title="t('teams.empty.title')" :description="t('teams.empty.description')" />
    </div>
    <BaseDialog :show="creating" :title="t('teams.createDialog.title')" @close="closeCreate">
      <form class="space-y-4" @submit.prevent="create">
        <label class="block"><span class="input-label">{{ t('teams.fields.name') }}</span><input v-model.trim="name" class="input" required maxlength="100" /></label>
        <label class="block"><span class="input-label">{{ t('teams.fields.description') }}</span><textarea v-model.trim="description" class="input" rows="3" maxlength="1000" /></label>
        <label class="flex items-center gap-2 text-sm"><input v-model="allowMemberKeys" type="checkbox" />{{ t('teams.fields.allowMemberKeyCreation') }}</label>
        <p v-if="actionError" role="alert" class="text-sm text-red-600 dark:text-red-400">{{ actionError }}</p>
        <div class="flex justify-end gap-2">
          <button type="button" class="btn btn-secondary" :disabled="working" @click="closeCreate">{{ t('common.cancel') }}</button>
          <button type="submit" class="btn btn-primary" :disabled="working">{{ t('teams.createDialog.submit') }}</button>
        </div>
      </form>
    </BaseDialog>
  </AppLayout>
</template>

<script setup lang="ts">
import { onMounted, ref } from 'vue'
import { useRouter } from 'vue-router'
import { useI18n } from 'vue-i18n'
import AppLayout from '@/components/layout/AppLayout.vue'
import BaseDialog from '@/components/common/BaseDialog.vue'
import EmptyState from '@/components/common/EmptyState.vue'
import { teamsAPI } from '@/api/teams'
import type { TeamSummary, TeamInvitation } from '@/types/teams'
import { extractTeamErrorMessage, formatTeamDateTime, formatTeamUsd } from '@/utils/teamFormat'

const { t } = useI18n()
const router = useRouter()
const items = ref<TeamSummary[]>([])
const pending = ref<TeamInvitation[]>([])
const loading = ref(false)
const working = ref(false)
const creating = ref(false)
const error = ref('')
const actionError = ref('')
const name = ref('')
const description = ref('')
const allowMemberKeys = ref(false)

async function load() {
  if (loading.value) return
  loading.value = true
  error.value = ''
  const [teams, invites] = await Promise.allSettled([teamsAPI.listMyTeams(), teamsAPI.listMyInvitations()])
  if (teams.status === 'fulfilled') items.value = teams.value
  else error.value = extractTeamErrorMessage(teams.reason, t('teams.states.loadFailed'))
  if (invites.status === 'fulfilled') pending.value = invites.value.filter((invite) => invite.status === 'pending')
  else if (!error.value) error.value = extractTeamErrorMessage(invites.reason, t('teams.invitations.loadFailed'))
  loading.value = false
}

function openCreate() {
  name.value = ''
  description.value = ''
  allowMemberKeys.value = false
  actionError.value = ''
  creating.value = true
}

function closeCreate() {
  if (!working.value) creating.value = false
}

async function create() {
  if (working.value || !name.value) return
  working.value = true
  actionError.value = ''
  try {
    const team = await teamsAPI.createTeam({ name: name.value, description: description.value, allow_member_key_creation: allowMemberKeys.value })
    creating.value = false
    await router.push(`/teams/${team.id}`)
  } catch (err) {
    actionError.value = extractTeamErrorMessage(err, t('teams.messages.createFailed'))
  } finally {
    working.value = false
  }
}

async function respond(invite: TeamInvitation, accept: boolean) {
  if (working.value) return
  working.value = true
  error.value = ''
  try {
    if (accept) {
      const member = await teamsAPI.acceptInvitationById(invite.id)
      pending.value = pending.value.filter((row) => row.id !== invite.id)
      await router.push(`/teams/${member.team_id}`)
    } else {
      await teamsAPI.declineInvitation(invite.id)
      pending.value = pending.value.filter((row) => row.id !== invite.id)
    }
  } catch (err) {
    error.value = extractTeamErrorMessage(err, t(accept ? 'teams.invitationsInbox.acceptFailed' : 'teams.invitationsInbox.declineFailed'))
  } finally {
    working.value = false
  }
}

onMounted(load)
</script>
