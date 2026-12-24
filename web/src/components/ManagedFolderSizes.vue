<script setup lang="ts">
import { onBeforeUnmount, onMounted, ref } from 'vue'
import Button from 'primevue/button'
import InputText from 'primevue/inputtext'
import ToggleSwitch from 'primevue/toggleswitch'
import { api } from '@/api/client'
import type { ManagedSizeSettings, ManagedSizeStatus } from '@/types/files'

const query = defineModel<string>('query', { required: true })
const props = defineProps<{ hasJob: (id: string) => boolean }>()
const emit = defineEmits<{ 'open-job': [id: string]; changed: [] }>()
const settings = ref<ManagedSizeSettings>()
const pathStatus = ref<ManagedSizeStatus>()
const error = ref('')
const busy = ref(false)
const selected = ref('')
let request: AbortController | undefined
let settingsRequest: AbortController | undefined
let timer: ReturnType<typeof setInterval> | undefined
const dateTime = new Intl.DateTimeFormat(undefined, { dateStyle: 'medium', timeStyle: 'short' })
const sizeNumber = new Intl.NumberFormat(undefined, { maximumFractionDigits: 2 })
function formatBytes(size: number) {
  const units = ['B', 'KiB', 'MiB', 'GiB', 'TiB', 'PiB']
  let unit = 0
  while (size >= 1024 && unit < units.length - 1) {
    size /= 1024
    unit++
  }
  return `${sizeNumber.format(size)} ${units[unit]}`
}
const labels: Record<ManagedSizeStatus['status'], string> = {
  unmanaged: 'Not managed',
  paused: 'Automatic refresh is off',
  attention: 'Needs attention',
  refreshing: 'Refreshing',
  waiting_for_subfolders: 'Waiting for subfolders',
  up_to_date: 'Up to date',
  queued: 'Queued',
  no_cached_total: 'Managed · no cached total',
  stale: 'Waiting for automatic refresh',
}

async function loadSettings() {
  if (settingsRequest) return
  const pending = new AbortController()
  settingsRequest = pending
  try {
    const result = await api.managedSizeSettings(pending.signal)
    if (!pending.signal.aborted) settings.value = result
  } catch {
    if (!pending.signal.aborted && !settings.value) error.value = 'Could not load managed folder sizes.'
  } finally {
    if (settingsRequest === pending) settingsRequest = undefined
  }
}

async function lookup(path: string, refresh = false) {
  if (!path.trim()) return
  if (!refresh) {
    selected.value = query.value = path.trim()
    pathStatus.value = undefined
    error.value = ''
    request?.abort()
  } else if (request) {
    return
  }
  const pending = new AbortController()
  request = pending
  try {
    const result = await api.managedSizeStatus(path.trim(), pending.signal)
    if (!pending.signal.aborted) {
      pathStatus.value = result
      error.value = ''
    }
  } catch (err) {
    if (!pending.signal.aborted) {
      pathStatus.value = undefined
      error.value = err instanceof Error ? err.message : 'Could not look up this folder.'
    }
  } finally {
    if (request === pending) request = undefined
  }
}

async function change(enabled: boolean, root?: string) {
  if (busy.value) return
  busy.value = true
  settingsRequest?.abort()
  error.value = ''
  try {
    settings.value = root ? await api.stopManagingSize(root) : await api.setManagedSizes(enabled)
    emit('changed')
    if (selected.value) await lookup(selected.value)
  } catch {
    error.value = 'Could not change folder size refresh settings.'
  } finally {
    busy.value = false
  }
}

onMounted(() => {
  void loadSettings()
  if (query.value) void lookup(query.value)
  timer = setInterval(() => {
    if (busy.value) return
    void loadSettings()
    if (selected.value) void lookup(selected.value, true)
  }, 5000)
})

onBeforeUnmount(() => {
  request?.abort()
  settingsRequest?.abort()
  clearInterval(timer)
})
</script>

<template>
  <section class="min-h-0 flex-1 space-y-4 overflow-y-auto overscroll-contain" aria-label="Managed folder sizes">
    <div class="flex items-start justify-between gap-3 rounded-lg border border-zinc-800 p-4">
      <div class="space-y-1">
        <h2 class="font-semibold">Managed folder sizes</h2>
        <p class="text-sm text-zinc-500">Keep folders and subfolders up to date after you use Calculate size.</p>
      </div>
      <ToggleSwitch :model-value="settings?.enabled ?? false" :disabled="!settings || busy"
        aria-label="Automatically refresh folder sizes" @update:model-value="change($event)" />
    </div>
    <form class="flex flex-wrap items-center gap-2" @submit.prevent="lookup(query)">
      <InputText v-model="query" class="min-w-0 flex-1" type="search" aria-label="Folder path"
        placeholder="Enter a folder path" size="small" />
      <Button label="Look up" type="submit" icon="pi pi-search" size="small" :disabled="!query.trim()" />
    </form>
    <p v-if="error" role="alert" class="webfile-text-error text-sm">{{ error }}</p>
    <article v-if="pathStatus" class="space-y-2 rounded-lg border border-zinc-800 p-4" aria-label="Folder refresh status">
      <h3 class="break-all font-semibold">{{ pathStatus.path }}</h3>
      <p class="text-sm" :class="{ 'webfile-text-error': pathStatus.status === 'attention' }">{{ labels[pathStatus.status] }}</p>
      <dl v-if="pathStatus.root" class="grid grid-cols-[auto_1fr] gap-x-4 gap-y-1 text-sm">
        <dt class="text-zinc-500">Managed by</dt>
        <dd class="break-all">{{ pathStatus.root }}</dd>
        <dt v-if="pathStatus.size !== undefined" class="text-zinc-500">Last saved size</dt>
        <dd v-if="pathStatus.size !== undefined">{{ formatBytes(pathStatus.size) }}</dd>
        <dt v-if="pathStatus.calculated_at" class="text-zinc-500">Last calculated</dt>
        <dd v-if="pathStatus.calculated_at">{{ dateTime.format(new Date(pathStatus.calculated_at)) }}</dd>
      </dl>
      <p v-if="pathStatus.diagnostic" class="text-sm">{{ pathStatus.diagnostic }}</p>
      <Button v-if="pathStatus.job_id && props.hasJob(pathStatus.job_id)" label="View refresh job" icon="pi pi-arrow-right" text size="small" @click="emit('open-job', pathStatus.job_id)" />
    </article>
    <div v-if="settings" class="space-y-2">
      <h3 class="text-sm font-semibold">Tracked folders</h3>
      <p v-if="settings.roots.length === 0" class="text-sm text-zinc-500">Folders appear here after a manual size calculation while automatic refresh is on.</p>
      <ul v-else class="divide-y divide-zinc-800 rounded-lg border border-zinc-800">
        <li v-for="root in settings.roots" :key="root" class="flex items-center justify-between gap-2 px-3 py-2">
          <button class="min-w-0 break-all text-left text-sm hover:underline" type="button" @click="lookup(root)">{{ root }}</button>
          <Button label="Stop refreshing" class="shrink-0" text severity="secondary" size="small" :aria-label="`Stop refreshing ${root}`"
            :disabled="busy" @click="change(false, root)" />
        </li>
      </ul>
    </div>
  </section>
</template>
