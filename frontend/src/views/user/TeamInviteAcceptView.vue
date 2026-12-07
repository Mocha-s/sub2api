<template>
  <component :is="auth.isAuthenticated ? AppLayout : AuthLayout">
    <section class="card mx-auto max-w-xl space-y-4 p-6">
      <h1 class="text-xl font-semibold">{{ t('teams.invitePage.title') }}</h1>
      <p v-if="loading" role="status">{{ t('common.loading') }}</p>
      <p v-if="error" role="alert" class="text-red-600 dark:text-red-400">{{ error }}</p>
      <template v-if="preview">
        <h2 class="text-lg font-semibold">{{ preview.team_name }}</h2>
        <p v-if="preview.team_description" class="whitespace-pre-wrap break-words text-sm text-gray-500">{{ preview.team_description }}</p>
        <dl class="space-y-2 text-sm">
          <div v-if="preview.inviter_name"><dt class="inline font-medium">{{ t('teams.invitePage.inviterLabel') }} </dt><dd class="inline">{{ preview.inviter_name }}</dd></div>
          <div v-if="preview.expires_at"><dt class="inline font-medium">{{ t('teams.invitePage.expiresLabel') }} </dt><dd class="inline">{{ formatTeamDateTime(preview.expires_at) }}</dd></div>
          <div><dt class="inline font-medium">{{ t('teams.members.roleLabel') }} </dt><dd class="inline">{{ t(`teams.roles.${preview.role}`) }}</dd></div>
        </dl>
        <div v-if="preview.already_member && auth.isAuthenticated" class="space-y-2">
          <p>{{ t('teams.invitePage.alreadyMemberDescription') }}</p>
          <RouterLink class="btn btn-primary" :to="`/teams/${preview.team_id}`">{{ t('teams.actions.openWorkspace') }}</RouterLink>
        </div>
        <p v-else-if="!preview.valid">{{ t('teams.invitePage.invalidDescription') }}</p>
        <button v-else-if="auth.isAuthenticated" type="button" class="btn btn-primary" :disabled="accepting" @click="accept">
          {{ t('teams.invitePage.acceptAndJoin') }}
        </button>
        <div v-else class="flex flex-wrap gap-2">
          <RouterLink class="btn btn-primary" :to="{ path: '/login', query: { redirect: route.fullPath } }">{{ t('teams.invitePage.signInToJoin') }}</RouterLink>
          <RouterLink v-if="app.cachedPublicSettings?.registration_enabled" class="btn btn-secondary" :to="{ path: '/register', query: { redirect: route.fullPath } }">{{ t('teams.invitePage.registerToJoin') }}</RouterLink>
        </div>
      </template>
      <RouterLink v-if="auth.isAuthenticated" class="block text-sm text-primary-600 dark:text-primary-400" to="/teams">{{ t('teams.invitePage.backToTeams') }}</RouterLink>
    </section>
  </component>
</template>

<script setup lang="ts">
import { computed, ref, watch } from 'vue'
import { useRoute, useRouter } from 'vue-router'
import { useI18n } from 'vue-i18n'
import AppLayout from '@/components/layout/AppLayout.vue'
import AuthLayout from '@/components/layout/AuthLayout.vue'
import { teamsAPI } from '@/api/teams'
import { useAppStore } from '@/stores/app'
import { useAuthStore } from '@/stores/auth'
import type { TeamInvitationPreview } from '@/types/teams'
import { formatTeamDateTime } from '@/utils/teamFormat'

const { t } = useI18n()
const route = useRoute()
const router = useRouter()
const app = useAppStore()
const auth = useAuthStore()
const token = computed(() => typeof route.params.token === 'string' ? route.params.token : '')
const preview = ref<TeamInvitationPreview>()
const loading = ref(false)
const accepting = ref(false)
const error = ref('')

watch([token, () => auth.isAuthenticated], async ([value], _, onCleanup) => {
  let stale = false
  onCleanup(() => { stale = true })
  preview.value = undefined
  error.value = ''
  if (!value) {
    loading.value = false
    error.value = t('teams.invitePage.missingToken')
    return
  }
  loading.value = true
  try {
    const result = await teamsAPI.getInvitationPreview(value)
    if (!stale) preview.value = result
  } catch {
    if (!stale) error.value = t('teams.invitePage.loadFailed')
  } finally {
    if (!stale) loading.value = false
  }
}, { immediate: true })

async function accept() {
  if (!auth.isAuthenticated || !preview.value?.valid || accepting.value) return
  const value = token.value
  accepting.value = true
  error.value = ''
  try {
    const result = await teamsAPI.acceptInvitationByToken(value)
    if (token.value === value) await router.push(`/teams/${result.team_id}`)
  } catch {
    if (token.value === value) error.value = t('teams.invitePage.acceptFailed')
  } finally {
    accepting.value = false
  }
}
</script>
