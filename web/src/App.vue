<script setup lang="ts">
import { nextTick, onBeforeUnmount, onMounted, ref, shallowRef, watch } from 'vue'
import Button from 'primevue/button'
import Dialog from '@/components/AppDialog.vue'
import ConfirmDialog from '@/components/AppConfirmDialog.vue'
import Message from 'primevue/message'
import ProgressSpinner from 'primevue/progressspinner'
import Toast from 'primevue/toast'
import { useToast } from 'primevue/usetoast'
import ExplorerWorkspace from '@/components/ExplorerWorkspace.vue'
import LoginView from '@/components/LoginView.vue'
import ElevationDialog from '@/components/ElevationDialog.vue'
import { provideTaskNotifications } from '@/composables/useTaskNotifications'
import { api, ApiError, type SessionStatus } from '@/api/client'
import { appPath } from '@/base'
import type { ElevationRequest } from '@/utils/elevation'

const session = ref<SessionStatus | null>(null)
const toast = useToast()
const taskNotifications = provideTaskNotifications()
const checking = ref(true)
const loginBusy = ref(false)
const loginError = ref('')
const sessionError = ref('')
const sessionExpired = ref(false)
const elevationVisible = ref(false)
const elevationBusy = ref(false)
const elevationError = ref('')
const elevationRequest = shallowRef<ElevationRequest>()
let elevationTimer: number | null = null
let sessionCheck: AbortController | null = null
let signingOut = false

watch(elevationVisible, visible => { if (!visible) elevationRequest.value = undefined })

onMounted(refreshSession)
onBeforeUnmount(() => {
  clearElevationTimer()
  cancelSessionCheck()
})

function cancelSessionCheck() {
  sessionCheck?.abort()
  sessionCheck = null
}

function applySession(status: SessionStatus) {
  if (!status.authenticated && session.value?.authenticated) {
    sessionExpired.value = true
    elevationVisible.value = false
    clearElevationTimer()
    if (document.fullscreenElement) void document.exitFullscreen().catch(() => undefined)
    return
  }
  session.value = status
  sessionExpired.value = false
  scheduleElevationExpiry()
}

function clearElevationTimer() {
  if (elevationTimer !== null) window.clearTimeout(elevationTimer)
  elevationTimer = null
}

function scheduleElevationExpiry() {
  clearElevationTimer()
  if (!session.value?.elevated || !session.value.elevation_expires_at) return
  const delay = Math.max(0, Date.parse(session.value.elevation_expires_at) - Date.now())
  elevationTimer = window.setTimeout(async () => {
    await refreshSession()
  }, delay + 250)
}

async function refreshSession() {
  if (sessionCheck) return
  const check = new AbortController()
  sessionCheck = check
  checking.value = session.value === null
  sessionError.value = ''
  loginError.value = ''
  try {
    const status = await api.session(check.signal)
    if (!check.signal.aborted) applySession(status)
  } catch (err) {
    if (check.signal.aborted) return
    if (err instanceof ApiError && (err.status === 401 || err.status === 403) && session.value?.mode === 'proxy') {
      applySession({ authenticated: false, mode: 'proxy' })
      return
    }
    sessionError.value = err instanceof ApiError
      ? `WebFile could not check your session: ${err.message}`
      : 'WebFile could not be reached. Check your connection and try again.'
  } finally {
    if (sessionCheck === check) {
      sessionCheck = null
      checking.value = false
    }
  }
}

function checkSessionAfterDisconnect() {
  if (session.value?.mode === 'none' || sessionExpired.value || loginBusy.value || elevationBusy.value || signingOut) return
  void refreshSession()
}

async function login(username: string, password: string) {
  cancelSessionCheck()
  loginBusy.value = true
  loginError.value = ''
  try {
    applySession(await api.login(username, password))
  } catch (err) {
    loginError.value = err instanceof Error ? err.message : String(err)
  } finally {
    loginBusy.value = false
  }
}

async function logout() {
  signingOut = true
  cancelSessionCheck()
  try {
    const logoutURL = session.value?.logout_url
    await api.logout()
    if (logoutURL) {
      await postExternalLogout(logoutURL)
      return
    }
    session.value = await api.session()
    sessionExpired.value = false
    scheduleElevationExpiry()
  } catch (err) {
    toast.add({ severity: 'error', summary: 'Could not sign out', detail: err instanceof Error ? err.message : String(err), life: 6000 })
  } finally {
    signingOut = false
  }
}

async function postExternalLogout(url: string) {
  const target = new URL(url, window.location.href)
  if (target.origin === window.location.origin) {
    const response = await fetch(target, {
      method: 'POST',
      credentials: 'include',
      redirect: 'follow',
    })
    if (!response.ok) throw new Error(`External logout failed with status ${response.status}`)
    window.location.assign(response.redirected ? response.url : appPath())
    return
  }

  const form = document.createElement('form')
  form.method = 'post'
  form.action = target.href
  form.hidden = true
  document.body.appendChild(form)
  form.submit()
}

function retryExternalAuthentication() { window.location.reload() }

async function elevate(password: string) {
  cancelSessionCheck()
  elevationBusy.value = true
  elevationError.value = ''
  const afterElevating = elevationRequest.value?.afterElevating
  let scope = ''
  try {
    const status = await api.elevate(password)
    applySession(status)
    if (status.authenticated && status.elevated) scope = status.elevation_expires_at ?? 'elevated'
    elevationVisible.value = false
  } catch (err) {
    elevationError.value = err instanceof Error ? err.message : String(err)
  } finally {
    elevationBusy.value = false
  }
  if (scope && afterElevating) {
    await nextTick()
    if (session.value?.elevated && !sessionExpired.value && (session.value.elevation_expires_at ?? 'elevated') === scope) afterElevating(scope)
  }
}

function requestElevation(request?: ElevationRequest) {
  if (!session.value?.elevation_available || session.value.elevated || sessionExpired.value || elevationVisible.value || elevationBusy.value) return
  elevationError.value = ''
  elevationRequest.value = request
  elevationVisible.value = true
}
</script>

<template>
  <main class="h-full bg-zinc-950 text-zinc-100">
    <Toast position="bottom-right" :close-button-props="{ autofocus: false }" @close="taskNotifications.onClose" />
    <ConfirmDialog />

    <div v-if="checking" class="grid h-full place-items-center">
      <ProgressSpinner class="h-10 w-10" />
    </div>
    <section v-else-if="sessionError && !session" class="grid h-full place-items-center p-6 text-center">
      <div class="max-w-md rounded-xl border border-zinc-800 bg-zinc-900 p-8 shadow-2xl">
        <i class="webfile-accent-warning pi pi-wifi mb-4 text-4xl" />
        <h1 class="text-xl font-semibold">Unable to connect to WebFile</h1>
        <p class="mt-2 text-sm text-zinc-400">{{ sessionError }}</p>
        <Button class="mt-6" label="Try again" icon="pi pi-refresh" @click="refreshSession" />
      </div>
    </section>
    <section v-else-if="!session?.authenticated && session?.mode === 'proxy'" class="grid h-full place-items-center p-6 text-center">
      <div class="max-w-md rounded-xl border border-zinc-800 bg-zinc-900 p-8 shadow-2xl">
        <i class="webfile-accent-info pi pi-shield mb-4 text-4xl" />
        <h1 class="text-xl font-semibold">External authentication required</h1>
        <p class="mt-2 text-sm text-zinc-400">Sign in through the configured authentication proxy, then try again.</p>
        <Button class="mt-6" label="Try again" icon="pi pi-refresh" @click="retryExternalAuthentication" />
      </div>
    </section>
    <LoginView
      v-else-if="!session?.authenticated"
      :busy="loginBusy"
      :error="loginError"
      @login="login"
    />
    <ExplorerWorkspace
      v-else
      v-show="!sessionExpired"
      :key="`${session.mode}:${session.user?.uid}:${session.user?.username}`"
      :username="session.user?.username ?? ''"
      :show-logout="session.mode === 'pam' || Boolean(session.logout_url)"
      :elevation-available="session.elevation_available === true"
      :elevated="session.elevated === true"
      :elevation-expires-at="session.elevation_expires_at"
      :session-expired="sessionExpired"
      @logout="logout"
      @request-elevation="requestElevation"
      @refresh-session="refreshSession"
      @connection-lost="checkSessionAfterDisconnect"
    />
    <Dialog :visible="sessionExpired" :busy="loginBusy" header="Session expired" modal :closable="false" :base-z-index="2000" :style="{ width: 'min(28rem, 94vw)' }">
      <div class="mb-4 flex items-center gap-3">
        <span class="flex h-11 w-11 shrink-0 items-center justify-center rounded-xl bg-zinc-800" aria-hidden="true">
          <i class="webfile-accent-warning pi pi-folder-open text-xl" />
        </span>
        <p v-if="session?.mode === 'pam'" class="text-sm">Sign in again to continue working.</p>
        <p v-else class="text-sm">Open your sign-in page in a new tab. Then return here and select <strong>Try again</strong>.</p>
      </div>
      <LoginView v-if="session?.mode === 'pam'" compact :username="session.user?.username" :busy="loginBusy" :error="loginError" @login="login" />
      <template v-else>
        <Message v-if="sessionError" severity="error" class="mb-4">{{ sessionError }}</Message>
        <div class="flex flex-wrap justify-end gap-2">
          <Button label="Try again" icon="pi pi-refresh" severity="secondary" text @click="refreshSession" />
          <Button data-dialog-primary as="a" :href="appPath()" target="_blank" rel="noopener" label="Open sign-in" icon="pi pi-external-link" />
        </div>
      </template>
    </Dialog>
    <ElevationDialog
      v-model:visible="elevationVisible"
      :username="session?.user?.username ?? ''"
      :busy="elevationBusy"
      :error="elevationError"
      :reason="elevationRequest?.reason"
      :retry="elevationRequest?.retry"
      @submit="elevate"
    />
  </main>
</template>
