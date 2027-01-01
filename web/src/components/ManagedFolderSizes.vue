<script setup lang="ts">
import { computed, nextTick, onBeforeUnmount, onMounted, ref } from 'vue'
import Button from 'primevue/button'
import DestinationDialog from './DestinationDialog.vue'
import TaskListRow from './TaskListRow.vue'
import TasksSplitView from './TasksSplitView.vue'
import { api, ApiError } from '@/api/client'
import type { ManagedSizeSettings, ManagedSizeStatus } from '@/types/files'

const selected = defineModel<string>('selection', { required: true })
const detail = defineModel<boolean>('detail', { required: true })
const props = defineProps<{
  hasJob: (id: string) => boolean
  currentPath: string
  showHidden: boolean
  hideInaccessible: boolean
  workerScope: string
}>()
const emit = defineEmits<{ 'open-job': [id: string]; changed: []; availability: [enabled: boolean]; 'refresh-session': [] }>()
const settings = ref<ManagedSizeSettings>()
const pathStatus = ref<ManagedSizeStatus>()
const selectedPath = computed(() => pathStatus.value?.path ?? selected.value)
const error = ref('')
const lookupError = ref('')
const busy = ref(false)
const heading = ref<HTMLElement>()
const rootsList = ref<HTMLElement>()
const lookupToolbar = ref<HTMLElement>()
const folderPickerVisible = ref(false)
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
const statuses: Record<ManagedSizeStatus['status'], [label: string, style: string]> = {
  unmanaged: ['Not managed', 'neutral'],
  paused: ['Automatic refresh is off', 'warning'],
  suspended: ['Automatic refresh is suspended', 'warning'],
  attention: ['Needs attention', 'error'],
  refreshing: ['Refreshing', 'processing'],
  waiting_for_subfolders: ['Waiting for subfolders', 'queued'],
  up_to_date: ['Up to date', 'success'],
  queued: ['Queued', 'queued'],
  no_cached_total: ['Managed · no cached total', 'neutral'],
  stale: ['Waiting for automatic refresh', 'queued'],
}
const statusBadge = computed(() => pathStatus.value ? statuses[pathStatus.value.status] : undefined)

async function loadSettings() {
  if (settingsRequest) return
  const pending = new AbortController()
  settingsRequest = pending
  try {
    const result = await api.managedSizeSettings(props.workerScope, pending.signal)
    if (!pending.signal.aborted) {
      settings.value = result
      emit('availability', result.enabled)
    }
  } catch (err) {
    if (!pending.signal.aborted) {
      if (!settings.value) error.value = 'Could not load managed folder sizes.'
      if (err instanceof ApiError && err.code === 'worker_scope_changed') emit('refresh-session')
    }
  } finally {
    if (settingsRequest === pending) settingsRequest = undefined
  }
}

function selectPath(path: string) {
  folderPickerVisible.value = false
  selected.value = path
  detail.value = true
  void lookup(path)
  if (window.matchMedia('(max-width: 639px)').matches) void nextTick(() => heading.value?.focus())
}

function openFolderPicker(event: MouseEvent) {
  if (event.currentTarget instanceof HTMLElement) event.currentTarget.focus({ preventScroll: true })
  folderPickerVisible.value = true
}

function backToFolders() {
  detail.value = false
  void nextTick(() => {
    const target = rootsList.value?.querySelector<HTMLElement>('[aria-current="true"]') ?? lookupToolbar.value?.querySelector('button')
    target?.focus({ preventScroll: true })
  })
}

async function lookup(path: string, refresh = false) {
  if (!path) return
  if (!refresh) {
    pathStatus.value = undefined
    lookupError.value = ''
    request?.abort()
  } else if (request) {
    return
  }
  const pending = new AbortController()
  request = pending
  try {
    const result = await api.managedSizeStatus(props.workerScope, path, pending.signal)
    if (!pending.signal.aborted) {
      pathStatus.value = result
      lookupError.value = ''
    }
  } catch (err) {
    if (!pending.signal.aborted) {
      pathStatus.value = undefined
      lookupError.value = err instanceof Error ? err.message : 'Could not look up this folder.'
      if (err instanceof ApiError && err.code === 'worker_scope_changed') emit('refresh-session')
    }
  } finally {
    if (request === pending) request = undefined
  }
}

async function stopRefreshing(root: string) {
  if (busy.value) return
  busy.value = true
  settingsRequest?.abort()
  error.value = ''
  try {
    settings.value = await api.stopManagingSize(props.workerScope, root)
    emit('changed')
    if (selected.value) await lookup(selected.value)
  } catch (err) {
    error.value = err instanceof Error ? err.message : 'Could not stop refreshing this folder.'
    if (err instanceof ApiError && err.code === 'worker_scope_changed') emit('refresh-session')
  } finally {
    busy.value = false
  }
}

onMounted(() => {
  void loadSettings()
  if (selected.value) void lookup(selected.value)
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
  <section class="flex min-h-0 flex-1 flex-col gap-3" aria-label="Managed folder sizes">
    <div ref="lookupToolbar" class="shrink-0 items-center" :class="selected && detail ? 'hidden sm:flex' : 'flex'">
      <Button label="Browse folders" icon="pi pi-folder-open" severity="secondary" outlined size="small" @click="openFolderPicker" />
    </div>
    <p v-if="error" role="alert" class="webfile-text-error text-sm">{{ error }}</p>
    <TasksSplitView>
      <section class="tasks-pane" :class="selected && detail ? 'hidden sm:block' : ''" aria-label="Tracked folders">
        <h3 class="px-3 pb-1 pt-2.5 text-sm font-semibold">Tracked folders</h3>
        <p v-if="!settings && !error" class="p-5 text-sm text-zinc-500">Loading tracked folders…</p>
        <template v-else-if="settings">
          <p v-if="settings.roots.length === 0" class="p-5 text-sm text-zinc-500">Folders appear here after you use Calculate size with automatic refresh on.</p>
          <ul v-else ref="rootsList" class="divide-y divide-[var(--p-content-border-color)]">
            <li v-for="root in settings.roots" :key="root">
              <TaskListRow :path="root" :aria-label="root" :selected="selected === root" @click="selectPath(root)" />
            </li>
          </ul>
        </template>
      </section>
      <section class="tasks-pane p-4" :class="selected && detail ? '' : 'hidden sm:block'" aria-label="Selected folder">
        <article v-if="selected" class="space-y-4" aria-label="Folder refresh status">
          <Button label="Back to results" icon="pi pi-arrow-left" text size="small" class="sm:!hidden" @click="backToFolders" />
          <div>
            <span v-if="statusBadge" class="mb-2 inline-block rounded-md px-2 py-0.5 text-xs" :class="`webfile-status-${statusBadge[1]}`">{{ statusBadge[0] }}</span>
            <h2 ref="heading" tabindex="-1" class="text-lg font-semibold [overflow-wrap:anywhere]" :aria-label="selectedPath">{{ selectedPath.split('/').pop() || selectedPath }}</h2>
            <p class="mt-1 select-text text-sm text-[var(--p-text-muted-color)] [overflow-wrap:anywhere]">{{ selectedPath }}</p>
          </div>
          <template v-if="pathStatus">
            <div class="flex flex-wrap gap-2 empty:hidden">
              <Button v-if="pathStatus.job_id && props.hasJob(pathStatus.job_id)" label="View size job" icon="pi pi-arrow-right" outlined size="small" @click="emit('open-job', pathStatus.job_id)" />
              <Button v-if="pathStatus.root === pathStatus.path && settings?.roots.includes(pathStatus.path)"
                label="Stop refreshing" icon="pi pi-times" text severity="secondary" size="small" :disabled="busy" @click="stopRefreshing(pathStatus.path)" />
            </div>
            <dl v-if="pathStatus.root" class="space-y-3 text-sm">
              <div v-if="pathStatus.root !== selectedPath">
                <dt class="text-xs text-zinc-500">Managed by</dt>
                <dd class="select-text [overflow-wrap:anywhere]">{{ pathStatus.root }}</dd>
              </div>
              <div v-if="pathStatus.size !== undefined">
                <dt class="text-xs text-zinc-500">Last saved size</dt>
                <dd>{{ formatBytes(pathStatus.size) }}</dd>
              </div>
              <div v-if="pathStatus.calculated_at">
                <dt class="text-xs text-zinc-500">Last calculated</dt>
                <dd><time :datetime="pathStatus.calculated_at">{{ dateTime.format(new Date(pathStatus.calculated_at)) }}</time></dd>
              </div>
            </dl>
            <p v-if="pathStatus.diagnostic" class="whitespace-pre-wrap text-sm [overflow-wrap:anywhere]">{{ pathStatus.diagnostic }}</p>
            <p v-if="pathStatus.more_issues && !pathStatus.issues?.length" class="text-sm text-zinc-500">
              Entries were omitted. Calculate the size again to record which entries could not be included.
            </p>
            <section v-if="pathStatus.issues?.length" class="space-y-2" aria-label="Entries that could not be included">
              <h4 class="text-sm font-semibold">Entries that could not be included</h4>
              <ul class="divide-y divide-[var(--p-content-border-color)] rounded-lg border border-[var(--p-content-border-color)]">
                <li v-for="issue in pathStatus.issues" :key="issue.path" class="space-y-1 px-3 py-2 text-sm">
                  <p class="font-medium [overflow-wrap:anywhere]">{{ issue.path }}</p>
                  <p class="text-zinc-500">{{ issue.reason }}</p>
                </li>
              </ul>
              <p v-if="pathStatus.more_issues" class="text-sm text-zinc-500">More entries were omitted. This list shows examples.</p>
            </section>
          </template>
          <p v-else-if="lookupError" role="alert" class="webfile-text-error text-sm">{{ lookupError }}</p>
          <p v-else role="status" class="text-sm text-zinc-500">Looking up folder…</p>
        </article>
        <p v-else class="text-sm text-zinc-500">Select a tracked folder or browse for a folder to see its refresh status.</p>
      </section>
    </TasksSplitView>
  </section>
  <DestinationDialog v-model:visible="folderPickerVisible" mode="folder-status" :count="1" :initial-path="currentPath"
    :show-hidden="showHidden" :hide-inaccessible="hideInaccessible" @submit="selectPath" />
</template>
