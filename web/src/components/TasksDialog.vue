<script setup lang="ts">
import { computed, nextTick, onBeforeUnmount, ref, useId, watch } from 'vue'
import Button from 'primevue/button'
import InputText from 'primevue/inputtext'
import Menu from 'primevue/menu'
import { useToast } from 'primevue/usetoast'
import Dialog from './AppDialog.vue'
import DestinationDialog from './DestinationDialog.vue'
import ManagedFolderSizes from './ManagedFolderSizes.vue'
import OperationDetails from './OperationDetails.vue'
import { api, ApiError } from '@/api/client'
import { useAppConfirm } from '@/composables/useAppConfirm'
import { canDiscardUpload } from '@/composables/useFileOperations'
import { compareThumbnailTimestamps } from '@/composables/useThumbnailJobs'
import type { JobHistoryRef, FileOperation, MaintenanceSuspension, ManagedSizeScheduledCheck, ThumbnailFailure, ThumbnailFailureCursor, VideoThumbnailJob } from '@/types/files'
import { isActiveOperation, isActiveThumbnailJob, isBackgroundOperation, isMaintenanceJob, operationLabel, operationStateLabel } from '@/utils/workItems'

type Tab = 'history' | 'jobs' | 'sizes'
type Filter = 'all' | 'active' | 'attention' | 'completed'
type View = { query: string; filter: Filter; oldestFirst: boolean; selection: string; detail: boolean; scroll: number; linked: boolean }
type State = { tab: Tab; history: View; jobs: View; failureCursors: ThumbnailFailureCursor[]; managedSelection: string; managedDetail: boolean }
type Row = {
  key: string
  label: string
  path: string
  status: string
  timestamp: string
  active: boolean
  attention: boolean
  completed: boolean
} & ({ operation: FileOperation } | { thumbnail: VideoThumbnailJob | ThumbnailFailure })

const props = defineProps<{
  visible: boolean
  storageKey: string
  workerScope: string
  requestedTab: 'jobs' | null
  operations: FileOperation[]
  thumbnails: VideoThumbnailJob[]
  currentPath: string
  showHidden: boolean
  hideInaccessible: boolean
}>()
const emit = defineEmits<{
  'update:visible': [visible: boolean]
  'clear-history': []
  'remove-history': [operation: FileOperation]
  undo: [operation: FileOperation]
  download: [operation: FileOperation]
  'start-job': [operation: FileOperation]
  'pause-job': [operation: FileOperation, scope: string]
  'pause-thumbnail': [job: VideoThumbnailJob, scope: string]
  'cancel-job': [operation: FileOperation]
  'cancel-thumbnail': [id: string, scope: string]
  'refresh-thumbnails': []
  'removed-job-history': [jobs: JobHistoryRef[]]
  'job-started': [operation: FileOperation]
  'management-changed': []
  'refresh-session': []
}>()
const confirm = useAppConfirm()
const toast = useToast()

function loadState(): State {
  function view(saved?: Partial<View>): View {
    return {
      query: typeof saved?.query === 'string' ? saved.query.slice(0, 200) : '',
      filter: saved?.filter === 'active' || saved?.filter === 'attention' || saved?.filter === 'completed' ? saved.filter : 'all',
      oldestFirst: saved?.oldestFirst === true,
      selection: typeof saved?.selection === 'string' ? saved.selection : '',
      detail: saved?.detail === true,
      linked: saved?.linked === true,
      scroll: typeof saved?.scroll === 'number' && Number.isFinite(saved.scroll) ? Math.max(0, saved.scroll) : 0,
    }
  }
  try {
    const saved = JSON.parse(localStorage.getItem(props.storageKey) ?? 'null')
    const failureCursors = Array.isArray(saved?.failureCursors) ? saved.failureCursors.filter(
      (item: Partial<ThumbnailFailureCursor> | null) => typeof item?.path === 'string' && typeof item?.updated_at === 'string',
    ) : []
    const managedPath = typeof saved?.managedPath === 'string' ? saved.managedPath : ''
    return { tab: saved?.tab === 'sizes' || saved?.tab === 'jobs' && saved?.managed === true ? 'sizes' : saved?.tab === 'jobs' ? 'jobs' : 'history',
      history: view(saved?.history), jobs: view(saved?.jobs), failureCursors,
      managedSelection: typeof saved?.managedSelection === 'string' ? saved.managedSelection : managedPath,
      managedDetail: saved?.managedDetail === true || saved?.managed === true && !!managedPath }
  } catch {
    return { tab: 'history', history: view(), jobs: view(), failureCursors: [], managedSelection: '', managedDetail: false }
  }
}

const state = ref(loadState())
const managedSizesEnabled = ref(false)
const activeTab = computed(() => state.value.tab === 'sizes' && !managedSizesEnabled.value ? 'jobs' : state.value.tab)
const suspension = ref<MaintenanceSuspension>()
const suspensionError = ref('')
let suspensionRead: AbortController | undefined
let suspensionWrite: AbortController | undefined
const suspensionBusy = ref(false)

function loadSuspension(clearError = true) {
  if (suspensionBusy.value) return
  suspensionRead?.abort()
  const request = new AbortController()
  suspensionRead = request
  if (clearError) suspensionError.value = ''
  void api.maintenanceSuspension(props.workerScope, request.signal).then(result => {
    if (!request.signal.aborted) suspension.value = result
  }).catch(err => {
    if (request.signal.aborted) return
    if (err instanceof ApiError && err.code === 'worker_scope_changed') {
      suspension.value = undefined
      suspensionError.value = err.message
      emit('refresh-session')
    } else {
      suspensionError.value ||= 'Could not load background worker status.'
    }
  })
}

async function toggleSuspension(worker: keyof MaintenanceSuspension) {
  if (!suspension.value || suspensionBusy.value) return
  moreTrigger?.focus({ preventScroll: true })
  suspensionRead?.abort()
  const request = new AbortController()
  suspensionWrite = request
  suspensionBusy.value = true
  suspensionError.value = ''
  let reconcile = false
  try {
    const result = await api.setMaintenanceSuspension(props.workerScope, worker, !suspension.value[worker], request.signal)
    if (!request.signal.aborted) suspension.value = result
  } catch (err) {
    if (!request.signal.aborted) {
      suspension.value = undefined
      suspensionError.value = err instanceof Error ? err.message : 'Could not change background worker status.'
      if (err instanceof ApiError && err.code === 'worker_scope_changed') emit('refresh-session')
      else reconcile = true
    }
  } finally {
    if (suspensionWrite === request) {
      suspensionBusy.value = false
      suspensionWrite = undefined
      if (reconcile && props.visible) loadSuspension(false)
    }
  }
}

const view = computed(() => activeTab.value === 'history' ? state.value.history : state.value.jobs)
const sizeSchedule = ref<ManagedSizeScheduledCheck[]>([])
const sizeScheduleError = ref(false)
const activeSizeJobs = computed(() => props.operations
  .filter(operation => operation.kind === 'refresh_folder_sizes' && isActiveOperation(operation)))
const showSizeSchedule = computed(() => activeTab.value === 'jobs' && (view.value.filter === 'all' || view.value.filter === 'active'))
const matchingScheduledChecks = computed(() => {
  if (!showSizeSchedule.value) return []
  const match = view.value.query.trim().toLocaleLowerCase(searchLocale)
  const current = new Set(activeSizeJobs.value.map(job => job.folder_check?.folder))
  return sizeSchedule.value.filter(check => !current.has(check.path) &&
    `Refresh folder sizes ${check.path}`.toLocaleLowerCase(searchLocale).includes(match))
})
const failures = ref<ThumbnailFailure[]>([])
const checkedFailureVersions = ref(new Set<string>())
const nextFailurePage = ref<ThumbnailFailureCursor>()
const currentFailureCursor = computed(() => state.value.failureCursors.at(-1))
const needsFailures = computed(() => props.visible && activeTab.value === 'jobs' && ['all', 'attention'].includes(state.value.jobs.filter))
const thumbnailPicker = ref(false)
const thumbnailStarting = ref(false)
const thumbnailStartError = ref('')

async function queueThumbnailScan(path: string) {
  if (thumbnailStarting.value) return
  const scope = props.workerScope
  thumbnailStarting.value = true
  thumbnailStartError.value = ''
  try {
    const job = await api.startThumbnailScan(scope, path)
    if (scope !== props.workerScope) return
    emit('job-started', job)
    thumbnailPicker.value = false
    openOperationJob(job.id)
  } catch (err) {
    if (scope === props.workerScope) {
      thumbnailStartError.value = err instanceof Error ? err.message : 'Could not queue the thumbnail scan.'
      if (err instanceof ApiError && err.code === 'worker_scope_changed') emit('refresh-session')
    }
  } finally {
    thumbnailStarting.value = false
  }
}

function openOperationJob(id: string) {
  selectTab('jobs')
  state.value.jobs.selection = `operation:${id}`
  state.value.jobs.detail = true
  state.value.jobs.linked = true
  focusNarrowDetail()
}
const loadingFailures = ref(false)
const loadError = ref(false)
const dismissError = ref('')
let failuresRequest: AbortController | undefined
let dismissRequest: AbortController | undefined
let bulkRemoveRequest: AbortController | undefined
const preparingBulkRemoval = ref(false)
const dismissing = ref(false)
let refreshTimer: ReturnType<typeof setTimeout> | undefined
let liveRefreshTimer: ReturnType<typeof setTimeout> | undefined
let undoTimer: ReturnType<typeof setInterval> | undefined
const clock = ref(Date.now())
const searchLocale = Intl.DateTimeFormat().resolvedOptions().locale
const failureVersion = (job: VideoThumbnailJob) => `${job.id}:${job.updated_at}`

function scheduleFailureRefresh() {
  clearTimeout(refreshTimer)
  failuresRequest?.abort()
  if (!needsFailures.value) {
    loadingFailures.value = false
    loadError.value = false
    return
  }
  loadingFailures.value = true
  refreshTimer = setTimeout(refreshFailures, 150)
}

function refreshFailures() {
  clearTimeout(refreshTimer)
  clearTimeout(liveRefreshTimer)
  liveRefreshTimer = undefined
  failuresRequest?.abort()
  if (!needsFailures.value) {
    loadingFailures.value = false
    loadError.value = false
    return
  }
  const request = new AbortController()
  failuresRequest = request
  loadingFailures.value = true
  loadError.value = false
  const stored = new Set(props.thumbnails.filter(job => job.failure_history === 'stored').map(failureVersion))
  void api.thumbnailFailures(props.workerScope, {
    query: state.value.jobs.query.trim(), locale: searchLocale, oldestFirst: state.value.jobs.oldestFirst, cursor: currentFailureCursor.value,
  }, request.signal).then(result => {
    if (request.signal.aborted) return
    failures.value = result.failures
    nextFailurePage.value = result.next
    checkedFailureVersions.value = stored
  }).catch(err => {
    if (request.signal.aborted) return
    loadError.value = true
    if (err instanceof ApiError && err.code === 'worker_scope_changed') emit('refresh-session')
  }).finally(() => {
    if (!request.signal.aborted) loadingFailures.value = false
  })
}

function scheduleLiveFailureRefresh() {
  if (!needsFailures.value || liveRefreshTimer !== undefined) return
  liveRefreshTimer = setTimeout(() => {
    liveRefreshTimer = undefined
    if (loadingFailures.value) scheduleLiveFailureRefresh()
    else refreshFailures()
  }, 250)
}

function changeFailurePage(next: boolean) {
  if (next) {
    if (!nextFailurePage.value) return
    state.value.failureCursors.push(nextFailurePage.value)
  } else {
    state.value.failureCursors.pop()
  }
  resetScroll()
  failures.value = []
  nextFailurePage.value = undefined
  refreshFailures()
}

async function dismissFailure(failure: ThumbnailFailure) {
  if (dismissing.value) return
  const request = new AbortController()
  dismissRequest = request
  dismissing.value = true
  dismissError.value = ''
  try {
    await api.dismissThumbnailFailure(props.workerScope, failure, request.signal)
    if (request.signal.aborted) return
    emit('removed-job-history', [{ ...failureRef(failure), path: failure.path }])
    emit('refresh-thumbnails')
    refreshFailures()
  } catch (err) {
    if (!request.signal.aborted) {
      dismissError.value = failure.path
      if (err instanceof ApiError && err.code === 'worker_scope_changed') emit('refresh-session')
    }
  } finally {
    dismissing.value = false
  }
}

const history = computed(() => props.operations.filter(operation => !isBackgroundOperation(operation) && !isActiveOperation(operation)).map(operationRow))
const localJobs = computed<Row[]>(() => [
  ...props.operations.filter(isBackgroundOperation).map(operationRow),
  ...props.thumbnails.filter(job => !job.scan_parent && isActiveThumbnailJob(job)).map(thumbnailRow),
])

function operationRow(operation: FileOperation): Row {
  const paths = new Set([...(operation.sources ?? []), operation.destination].filter(Boolean))
  return {
    key: `operation:${operation.id}`, label: operationLabel(operation),
    path: [...paths].join(' · '), status: operationStateLabel(operation),
    timestamp: operation.finished_at || operation.updated_at, active: isActiveOperation(operation),
    attention: operation.state === 'failed' || operation.state === 'interrupted' || !!operation.cleanup_error ||
      !!operation.skipped_sources?.length || !!operation.diagnostics?.some(item => item.warning),
    completed: operation.state === 'completed', operation,
  }
}

function thumbnailRow(thumbnail: VideoThumbnailJob | ThumbnailFailure): Row {
  const active = 'state' in thumbnail && isActiveThumbnailJob(thumbnail)
  const discovery = thumbnailFailurePhase(thumbnail) === 'discovering'
  const name = thumbnail.path.split('/').pop() || 'All folders'
  return {
    key: active ? `thumbnail:${thumbnail.id}` : `thumbnail-failure:${thumbnail.path}`,
    label: `${discovery ? 'Thumbnail discovery' : 'Video thumbnail'} · ${name}`, path: thumbnail.path,
    status: active ? (thumbnail.paused ? 'paused' : thumbnail.state) : 'failed', timestamp: thumbnail.updated_at,
    active, attention: !active, completed: false, thumbnail,
  }
}

function thumbnailFailurePhase(thumbnail: VideoThumbnailJob | ThumbnailFailure) {
  return 'state' in thumbnail ? thumbnail.failure_phase || thumbnail.state : thumbnail.phase
}

function filteredRows(items: Row[]) {
  const { query, filter, oldestFirst } = view.value
  const match = query.trim().toLocaleLowerCase(searchLocale)
  return items.filter(row =>
    (filter === 'all' || (filter === 'active' && row.active) || (filter === 'attention' && row.attention) || (filter === 'completed' && row.completed)) &&
    `${row.label} ${row.path}`.toLocaleLowerCase(searchLocale).includes(match),
  ).sort((left, right) => {
    if (left.active !== right.active) return left.active ? -1 : 1
    const difference = Date.parse(left.timestamp) - Date.parse(right.timestamp)
    return oldestFirst ? difference : -difference
  })
}

const matchingLocalJobs = computed(() => activeTab.value === 'jobs' ? filteredRows(localJobs.value) : [])
const matchingLocalHistory = computed(() => matchingLocalJobs.value.filter(row => !row.active))
const liveFailures = computed(() => {
  const latest = new Map<string, VideoThumbnailJob>()
  for (const job of props.thumbnails) {
    if (job.state !== 'failed' || !job.failure_history) continue
    const previous = latest.get(job.path)
    if (!previous || compareThumbnailTimestamps(job.updated_at, previous.updated_at) > 0) latest.set(job.path, job)
  }
  return filteredRows([...latest.values()].filter(job => !checkedFailureVersions.value.has(failureVersion(job))).map(thumbnailRow))
})
const rows = computed(() => {
  if (activeTab.value === 'history') return filteredRows(history.value)
  if (!needsFailures.value) return matchingLocalJobs.value
  const direction = view.value.oldestFirst ? 1 : -1
  const after = currentFailureCursor.value ? direction * Date.parse(currentFailureCursor.value.updated_at) : -Infinity
  const through = nextFailurePage.value ? direction * Date.parse(nextFailurePage.value.updated_at) : Infinity
  const localRows = matchingLocalJobs.value.filter(row => {
    const date = direction * Date.parse(row.timestamp)
    return row.active || date > after && date <= through
  })
  const visibleFailures = new Map(failures.value.map(failure => [failure.path, thumbnailRow(failure)]))
  for (const row of liveFailures.value) {
    const stored = visibleFailures.get(row.path)
    const pastCursor = !currentFailureCursor.value || direction * compareThumbnailTimestamps(row.timestamp, currentFailureCursor.value.updated_at) > 0
    const withinPage = !nextFailurePage.value || direction * compareThumbnailTimestamps(row.timestamp, nextFailurePage.value.updated_at) <= 0
    if (pastCursor && withinPage && (!stored || compareThumbnailTimestamps(row.timestamp, stored.timestamp) > 0)) {
      visibleFailures.set(row.path, row)
    }
  }
  return [...localRows, ...visibleFailures.values()].sort((left, right) =>
    Number(right.active) - Number(left.active) || direction * (Date.parse(left.timestamp) - Date.parse(right.timestamp)))
})
const matchingHistory = computed(() => matchingLocalHistory.value.length + (needsFailures.value ? failures.value.length : 0))
const moreMenu = ref<InstanceType<typeof Menu> | null>(null)
const moreMenuId = useId()
const moreExpanded = ref(false)
let moreTrigger: HTMLElement | undefined
const tabActions = computed(() => {
  if (activeTab.value === 'history') return [{
    label: 'Clear task history', icon: 'pi pi-trash', disabled: !history.value.length,
    command: () => {
      moreTrigger?.focus({ preventScroll: true })
      emit('clear-history')
    },
  }]
  const background = suspension.value
  const actions = [
    {
      label: 'Generate video thumbnails…', icon: 'pi pi-images',
      command: () => {
        moreTrigger?.focus({ preventScroll: true })
        thumbnailStartError.value = ''
        thumbnailPicker.value = true
      },
    },
    {
      label: 'Clear history', icon: 'pi pi-trash',
      disabled: !(matchingHistory.value || needsFailures.value && currentFailureCursor.value) ||
        preparingBulkRemoval.value || needsFailures.value && (loadingFailures.value || loadError.value),
      command: () => { void confirmClearMatchingJobHistory() },
    },
  ]
  if (!background) return actions
  const control = (worker: keyof MaintenanceSuspension, label: string) => {
    const paused = background[worker]
    return { label: `${paused ? 'Resume' : 'Suspend'} ${label}`, icon: paused ? 'pi pi-play' : 'pi pi-pause',
      disabled: suspensionBusy.value, command: () => { void toggleSuspension(worker) } }
  }
  return [actions[0], { separator: true }, control('thumbnails', 'background thumbnails'),
    ...(managedSizesEnabled.value || background.folder_sizes ? [control('folder_sizes', 'folder-size refresh')] : []),
    { separator: true }, actions[1]]
})

function toggleActions(event: MouseEvent) {
  if (event.currentTarget instanceof HTMLElement) moreTrigger = event.currentTarget
  moreMenu.value?.toggle(event)
}

async function confirmClearMatchingJobHistory() {
  if (preparingBulkRemoval.value) return
  const scope = props.workerScope
  const trigger = moreTrigger
  trigger?.focus({ preventScroll: true })
  const jobs: JobHistoryRef[] = matchingLocalHistory.value.flatMap(row => 'operation' in row
    ? [{ kind: row.operation.kind as JobHistoryRef['kind'], id: row.operation.id, updated_at: row.operation.updated_at }] : [])
  if (needsFailures.value) {
    if (!currentFailureCursor.value && !nextFailurePage.value) {
      jobs.push(...failures.value.map(failureRef))
    } else {
      const controller = new AbortController()
      bulkRemoveRequest = controller
      preparingBulkRemoval.value = true
      const options = { query: view.value.query.trim(), locale: searchLocale, oldestFirst: view.value.oldestFirst }
      try {
        let cursor: ThumbnailFailureCursor | undefined
        let asOf: string | undefined
        do {
          const page = await api.thumbnailFailures(scope, { ...options, cursor, asOf }, controller.signal)
          if (controller.signal.aborted) return
          jobs.push(...page.failures.map(failureRef))
          cursor = page.next
          asOf = page.as_of
        } while (cursor)
      } catch {
        if (!controller.signal.aborted) toast.add({ severity: 'error', summary: 'Could not load the matching job history', life: 3500 })
        return
      } finally {
        preparingBulkRemoval.value = false
      }
      await nextTick()
      trigger?.focus({ preventScroll: true })
    }
  }
  if (!jobs.length || scope !== props.workerScope) return
  jobs.sort((left, right) => (view.value.oldestFirst ? 1 : -1) * (Date.parse(left.updated_at) - Date.parse(right.updated_at)))
  let offset = 0
  let removedCount = 0
  confirm.require({
    header: 'Clear matching job history',
    message: jobs.length === 1
      ? 'Remove 1 finished job matching the current filters from history?'
      : `Remove ${jobs.length.toLocaleString()} finished jobs matching the current filters from history?`,
    icon: 'pi pi-exclamation-triangle',
    rejectLabel: 'Cancel',
    acceptLabel: 'Remove',
    acceptProps: { severity: 'danger' },
    accept: async () => {
      if (!props.visible || scope !== props.workerScope) return
      const controller = new AbortController()
      bulkRemoveRequest = controller
      const batchSize = 1000
      try {
        for (; offset < jobs.length; offset += batchSize) {
          const { removed } = await api.removeJobHistory(scope, jobs.slice(offset, offset + batchSize), controller.signal)
          if (controller.signal.aborted) return
          removedCount += removed.length
          const thumbnailVersions = new Map(removed.filter(job => job.kind === 'video_thumbnail').map(job => [job.id, job.updated_at]))
          failures.value = failures.value.filter(failure => thumbnailVersions.get(failure.id) !== failure.updated_at)
          emit('removed-job-history', removed)
        }
        if (state.value.failureCursors.length) {
          state.value.failureCursors = []
          resetScroll()
        }
        toast.add({
          severity: removedCount ? 'success' : 'info',
          summary: removedCount === 1 ? '1 job removed from history' : `${removedCount.toLocaleString()} jobs removed from history`,
          detail: removedCount < jobs.length ? 'Some selected jobs were unavailable or had changed.' : undefined,
          life: 3500,
        })
      } catch (err) {
        if (!controller.signal.aborted) {
          if (err instanceof ApiError && err.code === 'worker_scope_changed') emit('refresh-session')
          throw err
        }
      } finally {
        if (!controller.signal.aborted) {
          emit('refresh-thumbnails')
          refreshFailures()
        }
      }
    },
  })
}

function failureRef(failure: ThumbnailFailure): JobHistoryRef {
  return { kind: 'video_thumbnail', id: failure.id, updated_at: failure.updated_at }
}

const selected = computed(() => rows.value.find(row => row.key === view.value.selection) ??
  (activeTab.value === 'jobs' && view.value.linked ? localJobs.value.find(row => row.key === view.value.selection) : undefined))
const selectedOperation = computed(() => selected.value && 'operation' in selected.value ? selected.value.operation : undefined)
const folderCheckReasons = {
  change: 'Change detected',
  discovery: 'Checking a newly discovered folder',
  periodic: 'Periodic check due',
  restart: 'Resuming after restart',
}
const selectedThumbnail = computed(() => selected.value && 'thumbnail' in selected.value ? selected.value.thumbnail : undefined)
const thumbnailPhase = computed(() => {
  const thumbnail = selectedThumbnail.value
  const phase = thumbnail && thumbnailFailurePhase(thumbnail)
  switch (phase) {
    case 'settling': return 'Preparing source'
    case 'probing': return 'Checking source'
    case 'generating': return 'Generating video thumbnail'
    case 'publishing': return 'Saving to thumbnail cache'
    case 'discovering': return 'Scanning folders for videos'
    case 'queued': return 'Waiting in queue'
    default: return ''
  }
})
const list = ref<HTMLElement | null>(null)
const detailHeading = ref<HTMLElement | null>(null)
const restoreScroll = ref(true)
const narrowScreen = window.matchMedia('(max-width: 639px)')

watch(activeTab, () => {
  moreMenu.value?.hide()
  restoreScroll.value = true
})

watch([list, activeTab, () => rows.value.length, loadingFailures], () => {
  if (!restoreScroll.value || !list.value?.clientHeight || list.value.scrollHeight - list.value.clientHeight < view.value.scroll) return
  list.value.scrollTop = view.value.scroll
  restoreScroll.value = false
}, { flush: 'post' })

watch([() => props.visible, () => props.workerScope], ([visible], _, onCleanup) => {
  managedSizesEnabled.value = false
  if (!visible) return
  const request = new AbortController()
  onCleanup(() => request.abort())
  void api.managedSizeSettings(props.workerScope, request.signal).then(settings => {
    if (!request.signal.aborted) managedSizesEnabled.value = settings.enabled
  }).catch(() => { /* The tab requires a confirmed enabled setting. */ })
}, { immediate: true })

watch([() => props.visible, () => props.workerScope, managedSizesEnabled, showSizeSchedule], ([visible, scope, enabled, show], _, onCleanup) => {
  sizeSchedule.value = []
  sizeScheduleError.value = false
  if (!visible || !enabled || !show) return
  const request = new AbortController()
  let loading = false
  async function refresh() {
    if (loading || request.signal.aborted) return
    loading = true
    try {
      const checks = await api.managedSizeSchedule(scope, request.signal)
      if (!request.signal.aborted) {
        sizeSchedule.value = checks
        sizeScheduleError.value = false
      }
    } catch (error) {
      if (request.signal.aborted) return
      sizeSchedule.value = []
      sizeScheduleError.value = true
      if (error instanceof ApiError && error.code === 'worker_scope_changed') emit('refresh-session')
    } finally {
      loading = false
    }
  }
  const stop = watch(() => activeSizeJobs.value.map(job => job.id).join('\n'), refresh, { immediate: true })
  const interval = setInterval(refresh, 5000)
  onCleanup(() => {
    stop()
    clearInterval(interval)
    request.abort()
  })
}, { immediate: true })

watch([() => props.visible, () => props.workerScope], ([visible], previous) => {
  suspensionRead?.abort()
  if (previous?.[1] !== props.workerScope) {
    suspensionWrite?.abort()
    suspensionWrite = undefined
    suspensionBusy.value = false
  }
  suspension.value = undefined
  suspensionError.value = ''
  if (visible) loadSuspension()
}, { immediate: true })

watch(() => props.workerScope, () => {
  dismissRequest?.abort()
  bulkRemoveRequest?.abort()
  moreMenu.value?.hide()
  thumbnailPicker.value = false
  dismissError.value = ''
  state.value.jobs.selection = ''
  state.value.jobs.detail = false
  state.value.jobs.linked = false
  state.value.failureCursors = []
  failures.value = []
  checkedFailureVersions.value = new Set()
  nextFailurePage.value = undefined
  refreshFailures()
})

watch([() => props.visible, () => props.requestedTab], ([visible, tab]) => {
  if (visible) {
    if (tab) selectTab(tab)
    restoreScroll.value = true
    clock.value = Date.now()
    undoTimer ??= setInterval(() => { clock.value = Date.now() }, 1000)
  } else {
    moreMenu.value?.hide()
    thumbnailPicker.value = false
    failuresRequest?.abort()
    bulkRemoveRequest?.abort()
    clearTimeout(refreshTimer)
    clearTimeout(liveRefreshTimer)
    liveRefreshTimer = undefined
    clearInterval(undoTimer)
    undoTimer = undefined
  }
})

watch(() => props.thumbnails.filter(job => job.state === 'failed').map(job => `${failureVersion(job)}:${job.failure_history}`).join(), () => {
  scheduleLiveFailureRefresh()
})

watch([() => state.value.jobs.query, () => state.value.jobs.oldestFirst, () => state.value.jobs.filter], () => {
  if (preparingBulkRemoval.value) bulkRemoveRequest?.abort()
  state.value.failureCursors = []
  failures.value = []
  nextFailurePage.value = undefined
  scheduleFailureRefresh()
})

watch(needsFailures, () => {
  if (preparingBulkRemoval.value) bulkRemoveRequest?.abort()
  refreshFailures()
})

watch(state, () => {
  try { localStorage.setItem(props.storageKey, JSON.stringify(state.value)) }
  catch { /* Keep the state in memory if storage is unavailable. */ }
}, { deep: true })

onBeforeUnmount(() => {
  suspensionRead?.abort()
  suspensionWrite?.abort()
  failuresRequest?.abort()
  dismissRequest?.abort()
  bulkRemoveRequest?.abort()
  clearTimeout(refreshTimer)
  clearTimeout(liveRefreshTimer)
  clearInterval(undoTimer)
})

function selectTab(tab: Tab) {
  if (state.value.tab === tab) return
  moreMenu.value?.hide()
  state.value.tab = tab
  restoreScroll.value = true
}

function selectRow(row: Row) {
  view.value.selection = row.key
  view.value.detail = true
  view.value.linked = false
  focusNarrowDetail()
}

function focusNarrowDetail() {
  if (narrowScreen.matches) requestAnimationFrame(() => detailHeading.value?.focus())
}

function backToList() {
  restoreScroll.value = true
  view.value.detail = false
  requestAnimationFrame(() => {
    const container = list.value
    if (!container) return
    container.scrollTop = view.value.scroll
    const target = container.querySelector<HTMLElement>('[aria-current="true"]') ?? container
    target.focus({ preventScroll: true })
  })
}

function resetScroll() {
  view.value.scroll = 0
  if (list.value) list.value.scrollTop = 0
}

function saveScroll(event: Event) {
  const target = event.currentTarget as HTMLElement
  if (!target.clientHeight || restoreScroll.value && target.scrollTop === 0) return
  restoreScroll.value = false
  view.value.scroll = target.scrollTop
}

function canUndo(operation: FileOperation) {
  return !operation.elevation_ended && operation.undo_available && operation.state === 'completed' && !!operation.undo_expires_at && Date.parse(operation.undo_expires_at) > clock.value
}

const dateTime = new Intl.DateTimeFormat(undefined, { dateStyle: 'medium', timeStyle: 'short' })

function statusClass(row: Row) {
  if (row.active) return row.status === 'queued' || row.status === 'settling' ? 'webfile-status-queued' : 'webfile-status-processing'
  if (row.attention) return row.status === 'failed' ? 'webfile-status-error' : 'webfile-status-warning'
  return row.completed ? 'webfile-status-success' : 'webfile-status-neutral'
}
</script>

<template>
  <Dialog :visible="visible" header="Tasks" modal :style="{ width: 'min(72rem, 96vw)', height: 'min(44rem, 90dvh)' }"
    :content-style="{ display: 'flex', flexDirection: 'column', flex: '1', minHeight: '0', overflow: 'hidden' }"
    @update:visible="emit('update:visible', $event)">
    <div class="flex min-h-0 flex-1 flex-col gap-3">
      <div class="flex shrink-0 flex-wrap items-center justify-between gap-x-3 gap-y-2 border-b border-zinc-800 pb-3">
        <div class="tasks-navigation grid w-full gap-1 rounded-lg p-1 sm:flex sm:w-auto"
          :class="managedSizesEnabled ? 'grid-cols-[1fr_auto_1fr]' : 'grid-cols-2'" role="group" aria-label="Tasks view">
          <button type="button" class="tasks-tab" :aria-pressed="activeTab === 'history'" @click="selectTab('history')">Task history</button>
          <button type="button" class="tasks-tab" :aria-pressed="activeTab === 'jobs'" @click="selectTab('jobs')">Jobs</button>
          <button v-if="managedSizesEnabled" type="button" class="tasks-tab" :aria-pressed="activeTab === 'sizes'" @click="selectTab('sizes')">Folder sizes</button>
        </div>
        <div v-show="activeTab !== 'sizes'" class="ml-auto flex shrink-0 items-center">
          <Button label="Actions" icon="pi pi-chevron-down" icon-pos="right" size="small" severity="secondary" outlined aria-haspopup="menu"
            :aria-expanded="moreExpanded" :aria-controls="moreMenuId" @click="toggleActions" />
          <Menu :id="moreMenuId" ref="moreMenu" popup :model="tabActions" :base-z-index="1100" aria-label="Actions"
            @show="moreExpanded = true" @hide="moreExpanded = false" />
        </div>
      </div>

      <div v-if="activeTab !== 'history' && (suspension?.thumbnails || suspension?.folder_sizes)" class="flex shrink-0 flex-wrap gap-2 text-sm" role="status">
        <span v-if="suspension?.thumbnails" class="webfile-status-warning rounded px-2 py-1">Background thumbnails suspended</span>
        <span v-if="suspension?.folder_sizes" class="webfile-status-warning rounded px-2 py-1">Folder-size refresh suspended</span>
      </div>
      <div v-if="activeTab === 'jobs' && suspensionError" class="flex shrink-0 items-center gap-2 text-sm" role="alert">
        <span class="webfile-text-error">{{ suspensionError }}</span>
        <Button label="Reload worker status" size="small" text @click="loadSuspension()" />
      </div>

      <ManagedFolderSizes v-if="activeTab === 'sizes' && visible" :key="workerScope" :worker-scope="workerScope" v-model:selection="state.managedSelection"
        v-model:detail="state.managedDetail" :has-job="id => operations.some(job => job.id === id)" :current-path="currentPath"
        :show-hidden="showHidden" :hide-inaccessible="hideInaccessible"
        @open-job="openOperationJob" @availability="managedSizesEnabled = $event" @changed="emit('management-changed')" @refresh-session="emit('refresh-session')" />
      <template v-else-if="activeTab !== 'sizes'">
      <div class="tasks-filters shrink-0 items-center gap-2" :class="selected && view.detail ? 'hidden sm:grid' : 'grid'" role="group" aria-label="Search and filters">
        <InputText v-model="view.query" class="col-span-2 min-w-0 sm:col-span-1" type="search" aria-label="Search tasks and jobs" placeholder="Search name or path" maxlength="200" size="small" @update:model-value="resetScroll" />
        <select v-model="view.filter" class="tasks-select" aria-label="Filter by status" @change="resetScroll">
          <option value="all">All statuses</option>
          <option v-if="activeTab === 'jobs'" value="active">Active and queued</option>
          <option value="attention">Needs attention</option>
          <option value="completed">Completed</option>
        </select>
        <select v-model="view.oldestFirst" class="tasks-select" aria-label="Sort by date" @change="resetScroll">
          <option :value="false">Newest first</option>
          <option :value="true">Oldest first</option>
        </select>
      </div>

      <div v-if="activeTab === 'jobs' && loadError" class="flex items-center gap-2 text-sm" role="status">
        <span class="webfile-text-error">Thumbnail failure history could not be loaded.</span>
        <Button label="Retry" text size="small" @click="refreshFailures" />
      </div>

      <div class="grid min-h-0 flex-1 grid-rows-[minmax(0,1fr)] gap-3 sm:grid-cols-[minmax(0,2fr)_minmax(0,3fr)]">
        <div :key="activeTab" ref="list" class="min-h-0 overflow-y-auto overscroll-contain rounded-lg border border-zinc-800"
          :class="{ 'hidden sm:block': selected && view.detail }" :aria-label="activeTab === 'history' ? 'Task history results' : 'Job results'"
          role="region" tabindex="-1" @scroll.passive="saveScroll">
          <section v-if="matchingScheduledChecks.length" aria-label="Upcoming folder-size checks" class="space-y-2 border-b border-zinc-800 px-3 py-3">
            <h3 class="text-xs font-medium text-zinc-500">Upcoming folder-size checks</h3>
            <ol class="space-y-2 text-sm">
              <li v-for="check in matchingScheduledChecks" :key="check.path" class="flex flex-wrap items-baseline justify-between gap-x-3">
                <span class="min-w-0 break-words">{{ check.path }}</span>
                <time :datetime="check.due_at" class="text-xs text-zinc-500">{{ Date.parse(check.due_at) <= clock ? 'Due now' : dateTime.format(new Date(check.due_at)) }}</time>
              </li>
            </ol>
          </section>
          <p v-if="sizeScheduleError && showSizeSchedule" class="px-3 py-3 text-sm text-zinc-500" role="status">Could not load upcoming folder-size checks.</p>
          <p v-if="!rows.length && !matchingScheduledChecks.length" class="p-5 text-sm text-zinc-500">
            {{ activeTab === 'jobs' && loadingFailures ? 'Loading jobs…' : view.query || view.filter !== 'all' ? 'No matches.' : activeTab === 'history' ? 'No file task history yet.' : 'No jobs to show.' }}
          </p>
          <button v-for="row in rows" :key="row.key" type="button"
            class="tasks-row block w-full border-b border-zinc-800 px-3 py-3 text-left last:border-b-0"
            :aria-current="selected?.key === row.key ? 'true' : undefined" @click="selectRow(row)">
            <span class="flex items-start justify-between gap-2">
              <span class="min-w-0 break-words text-sm font-medium">{{ row.label }}</span>
              <span class="shrink-0 rounded-md px-1.5 py-0.5 text-[0.7rem] capitalize" :class="statusClass(row)" data-task-status>{{ row.status }}</span>
            </span>
            <span v-if="'operation' in row && row.operation.elevated" class="webfile-status-warning mt-1 inline-block rounded px-1.5 py-0.5 text-xs">Elevated</span>
            <span class="mt-1 block truncate text-xs text-zinc-500">{{ row.path }}</span>
          </button>
        </div>

        <section class="min-h-0 overflow-y-auto overscroll-contain rounded-lg border border-zinc-800 p-4 sm:p-5"
          :class="selected && view.detail ? '' : 'hidden sm:block'" aria-label="Selected task or job">
          <article v-if="selected" :key="selected.key" class="space-y-4">
            <Button label="Back to results" icon="pi pi-arrow-left" text size="small" class="sm:!hidden" @click="backToList" />
            <div>
              <div class="mb-2 flex flex-wrap items-center gap-2">
                <span class="rounded-md px-2 py-0.5 text-xs capitalize" data-task-status :class="statusClass(selected)">{{ selected.status }}</span>
                <span v-if="selectedOperation?.elevated" class="webfile-status-warning rounded px-1.5 py-0.5 text-xs">Elevated</span>
                <time class="text-xs text-zinc-500" :datetime="selected.timestamp">{{ dateTime.format(new Date(selected.timestamp)) }}</time>
              </div>
              <h2 ref="detailHeading" tabindex="-1" class="break-words text-lg font-semibold">{{ selected.label }}</h2>
              <p v-if="selectedOperation?.kind !== 'refresh_folder_sizes'" class="mt-1 break-words text-sm text-zinc-500">{{ selected.path }}</p>
            </div>

            <template v-if="selectedOperation">
              <dl v-if="selectedOperation.kind === 'refresh_folder_sizes'" class="space-y-3 text-sm">
                <div>
                  <dt class="text-xs text-zinc-500">Managed root</dt>
                  <dd class="break-words">{{ selected.path }}</dd>
                </div>
                <template v-if="selectedOperation.folder_check">
                  <div>
                    <dt class="text-xs text-zinc-500">{{ selected.active ? 'Current folder' : 'Last folder' }}</dt>
                    <dd class="break-words">{{ selectedOperation.folder_check.folder }}</dd>
                  </div>
                  <div>
                    <dt class="text-xs text-zinc-500">Reason</dt>
                    <dd>{{ folderCheckReasons[selectedOperation.folder_check.reason] }}</dd>
                    <dd v-if="selectedOperation.folder_check.changed && selectedOperation.folder_check.changed !== selectedOperation.folder_check.folder"
                      class="break-words text-zinc-500">{{ selectedOperation.folder_check.changed }}</dd>
                  </div>
                </template>
              </dl>
              <section v-if="selected.active && selectedOperation.kind === 'refresh_folder_sizes' && selectedOperation.upcoming_folder_checks?.length"
                aria-label="Up next" class="space-y-1 text-sm">
                <h3 class="text-xs text-zinc-500">Up next</h3>
                <ol class="list-decimal space-y-1 pl-5">
                  <li v-for="folder in selectedOperation.upcoming_folder_checks" :key="folder" class="break-words">{{ folder }}</li>
                </ol>
              </section>
              <p v-if="selected.active && selectedOperation.state !== 'queued'" role="status" class="text-sm">
                <i v-if="!selectedOperation.paused" class="pi pi-spinner mr-1 motion-safe:animate-spin" aria-hidden="true" />{{ selectedOperation.message || selectedOperation.phase || 'Calculating folder size…' }}
              </p>
              <p v-if="selected.active && selectedOperation.state === 'queued' && selectedOperation.queue_position" class="text-sm text-zinc-500">Queue position {{ selectedOperation.queue_position }}</p>
              <p v-if="selectedOperation.error" class="webfile-text-error break-words text-sm">{{ selectedOperation.error }}</p>
              <p v-if="selectedOperation.cleanup_error" class="webfile-text-error break-words text-sm">Cleanup: {{ selectedOperation.cleanup_error }}</p>
              <template v-if="selectedOperation.diagnostics?.length">
                <div v-for="(item, index) in selectedOperation.diagnostics" :key="index" class="space-y-1">
                  <h3 class="text-sm font-medium">
                    {{ item.warning ? 'Warning' : 'Failure details' }}<template v-if="item.phase"> · {{ item.phase.replaceAll('_', ' ') }}</template>
                  </h3>
                  <p v-if="item.detail && item.detail !== selectedOperation.error" class="select-text whitespace-pre-wrap break-words text-sm">{{ item.detail }}</p>
                  <p v-if="!item.detail" class="text-sm text-zinc-500">Check the server logs for task {{ selectedOperation.id }}.</p>
                </div>
              </template>
              <p v-if="selectedOperation.undo_reason" class="text-sm text-zinc-500">{{ selectedOperation.undo_reason }}</p>
              <p v-if="canUndo(selectedOperation) && selectedOperation.undo_expires_at" class="text-sm text-zinc-500">Undo available until {{ dateTime.format(new Date(selectedOperation.undo_expires_at)) }}</p>
              <OperationDetails :operation="selectedOperation" :show-result="!selected.active" />
              <div class="flex flex-wrap gap-2" data-task-actions>
                <Button v-if="selected.active && selectedOperation.state === 'queued' && !selectedOperation.paused && !isMaintenanceJob(selectedOperation)" label="Start now" icon="pi pi-play"
                  size="small" severity="secondary" outlined @click="emit('start-job', selectedOperation)" />
                <Button v-if="selectedOperation.kind === 'generate_thumbnails' && !selected.active" label="Run again" icon="pi pi-refresh"
                  size="small" severity="secondary" outlined :loading="thumbnailStarting" @click="queueThumbnailScan(selectedOperation.sources?.[0] ?? '')" />
                <p v-if="thumbnailStartError && selectedOperation.kind === 'generate_thumbnails' && !thumbnailPicker" class="webfile-text-error text-sm" role="alert">{{ thumbnailStartError }}</p>
                <Button v-if="activeTab === 'jobs' && selectedOperation.cancellable && (selectedOperation.state === 'running' || (selectedOperation.state === 'queued' && selectedOperation.paused))"
                  :label="selectedOperation.paused && !selectedOperation.worker_suspended ? 'Resume' : 'Pause'"
                  :icon="selectedOperation.paused && !selectedOperation.worker_suspended ? 'pi pi-play' : 'pi pi-pause'"
                  :disabled="selectedOperation.worker_suspended" size="small" severity="secondary" outlined @click="emit('pause-job', selectedOperation, workerScope)" />
                <Button v-if="selected.active && selectedOperation.cancellable" label="Cancel" size="small" severity="secondary" outlined @click="emit('cancel-job', selectedOperation)" />
                <Button v-if="canUndo(selectedOperation)" label="Undo" icon="pi pi-undo" size="small" severity="secondary" outlined
                  :aria-label="`Undo ${selected.label}`" @click="emit('undo', selectedOperation)" />
                <Button v-if="!selectedOperation.elevation_ended && selectedOperation.kind === 'archive' && selectedOperation.state === 'completed' && selectedOperation.phase === 'completed'"
                  label="Download" icon="pi pi-download" size="small" :aria-label="`Download ${selected.label}`" @click="emit('download', selectedOperation)" />
                <Button v-if="!selected.active" :label="canDiscardUpload(selectedOperation) ? 'Discard partial upload' : 'Remove from history'"
                  icon="pi pi-times" size="small" severity="secondary" text :aria-label="canDiscardUpload(selectedOperation) ? 'Discard partial upload' : `Remove ${selected.label} from history`"
                  @click="emit('remove-history', selectedOperation)" />
              </div>
            </template>

            <template v-if="selectedThumbnail">
              <p v-if="thumbnailPhase && selected.status !== 'paused'" class="text-sm text-zinc-500">{{ thumbnailPhase }}</p>
              <p v-if="selectedThumbnail.error" class="webfile-text-error break-words text-sm">{{ selectedThumbnail.error }}</p>
              <div v-if="selectedThumbnail.diagnostic" class="space-y-2">
                <h3 class="text-sm font-medium">{{ ['probing', 'generating'].includes(thumbnailFailurePhase(selectedThumbnail)) ? 'Tool output' : 'Failure details' }}</h3>
                <pre class="select-text whitespace-pre-wrap break-all rounded-md border border-zinc-800 p-3 text-xs">{{ selectedThumbnail.diagnostic }}</pre>
              </div>
              <p v-else-if="selected.status === 'failed'" class="text-sm text-zinc-500">Check the server logs for job {{ selectedThumbnail.id }}.</p>
              <p v-if="'failure_history' in selectedThumbnail && selectedThumbnail.failure_history === 'unavailable'" class="text-sm text-zinc-500">Could not save this failure to history.</p>
              <p v-if="'occurrences' in selectedThumbnail && selectedThumbnail.occurrences > 1" class="text-sm text-zinc-500">{{ selectedThumbnail.phase === 'discovering' ? 'Failed scans recorded' : 'Failures recorded for this file' }}: {{ selectedThumbnail.occurrences }}</p>
              <template v-if="'occurrences' in selectedThumbnail">
                <p v-if="dismissError === selectedThumbnail.path" role="status" class="webfile-text-error text-sm">Could not dismiss thumbnail failure.</p>
                <Button label="Dismiss" aria-label="Dismiss" icon="pi pi-times" text severity="secondary" size="small" :loading="dismissing" @click="dismissFailure(selectedThumbnail)" />
              </template>
              <template v-if="'state' in selectedThumbnail && selected.active">
                <p v-if="selectedThumbnail.queue_position" class="text-sm text-zinc-500">Queue position {{ selectedThumbnail.queue_position }}</p>
                <Button v-if="selectedThumbnail.cancellable && (selectedThumbnail.started_at || selectedThumbnail.paused || ['probing', 'generating', 'publishing'].includes(selectedThumbnail.state))"
                  :label="selectedThumbnail.paused ? 'Resume' : 'Pause'" :icon="selectedThumbnail.paused ? 'pi pi-play' : 'pi pi-pause'"
                  size="small" severity="secondary" outlined @click="emit('pause-thumbnail', selectedThumbnail, workerScope)" />
                <Button v-if="selectedThumbnail.cancellable" label="Cancel" size="small" severity="secondary" outlined @click="emit('cancel-thumbnail', selectedThumbnail.id, workerScope)" />
              </template>
            </template>
          </article>
          <p v-else class="text-sm text-zinc-500">{{ activeTab === 'jobs' ? 'Select a job to see its progress or failure details.' : 'Select a task to see its result and available actions.' }}</p>
        </section>
      </div>
      <div v-if="needsFailures && (currentFailureCursor || nextFailurePage)" class="shrink-0 items-center justify-between gap-2 text-xs text-zinc-500"
        :class="selected && view.detail ? 'hidden sm:flex' : 'flex'" aria-label="Thumbnail failure pages">
        <span>Thumbnail failures · Page {{ state.failureCursors.length + 1 }}</span>
        <div class="flex gap-1">
          <Button label="Previous" size="small" text :disabled="loadingFailures || !currentFailureCursor" @click="changeFailurePage(false)" />
          <Button label="Next" size="small" text :disabled="loadingFailures || !nextFailurePage" @click="changeFailurePage(true)" />
        </div>
      </div>
      </template>
    </div>
  </Dialog>
  <DestinationDialog v-model:visible="thumbnailPicker" mode="thumbnail-scan" :busy="thumbnailStarting" :count="1"
    :initial-path="currentPath" :show-hidden="showHidden" :hide-inaccessible="hideInaccessible"
    :submission-error="thumbnailStartError" @submit="queueThumbnailScan" />
</template>

<style scoped>
.tasks-navigation { background: var(--p-content-hover-background); }
.tasks-tab {
  min-width: 0;
  padding: 0.42rem 0.65rem;
  border-radius: var(--p-border-radius-md);
  color: var(--p-text-muted-color);
  font-size: 0.875rem;
  font-weight: 500;
  white-space: nowrap;
}
.tasks-tab:hover { color: var(--p-text-color); }
.tasks-tab[aria-pressed="true"] {
  background: var(--p-content-background);
  box-shadow: 0 0 0 1px var(--p-content-border-color);
  color: var(--p-text-color);
}
.tasks-tab:focus-visible { outline: 2px solid var(--p-primary-color); outline-offset: 1px; }
.tasks-filters { grid-template-columns: repeat(2, minmax(0, 1fr)); }
@media (min-width: 640px) {
  .tasks-filters { grid-template-columns: minmax(0, 1fr) 10rem 8.5rem; }
}
.tasks-select {
  width: 100%;
  min-width: 0;
  padding: 0.4rem 0.5rem;
  border: 1px solid var(--p-content-border-color);
  border-radius: var(--p-border-radius-md);
  background-color: var(--p-content-background);
  color: var(--p-text-color);
  font-size: 0.875rem;
}
.tasks-row:hover { background: var(--p-content-hover-background); }
.tasks-row[aria-current="true"] { background: var(--webfile-processing-bg); }
.tasks-row:focus-visible { outline: 2px solid var(--p-primary-color); outline-offset: -2px; }
</style>
