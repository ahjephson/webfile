import { computed, inject, onBeforeUnmount, provide, ref, watch, type InjectionKey } from 'vue'
import { api, ApiError } from '@/api/client'
import { useTaskNotifications } from '@/composables/useTaskNotifications'
import type { JobHistoryRef, FileOperation, FileOperationRequest, OperationOptions } from '@/types/files'
import { isActiveOperation, isBackgroundOperation } from '@/utils/workItems'

const terminalStates = ['completed', 'failed', 'cancelled', 'interrupted']

export function canDiscardUpload(operation: FileOperation): boolean {
  return !operation.elevation_ended && operation.kind === 'upload' && operation.phase !== 'expired' &&
    operation.bytes_done > 0 && ['failed', 'interrupted'].includes(operation.state)
}

function retainOperations(operations: FileOperation[]): FileOperation[] {
  const undoCount = operations.filter(operation => operation.undo_available).length
  let history = 0
  return operations.filter(operation => isActiveOperation(operation) || isBackgroundOperation(operation) || operation.undo_available || history++ < 100 - undoCount)
}

function updatedAfter(left: FileOperation, right: FileOperation): boolean {
  const milliseconds = Date.parse(left.updated_at) - Date.parse(right.updated_at)
  if (milliseconds !== 0) return milliseconds > 0
  // Go timestamps can distinguish events within the same JavaScript millisecond.
  const fraction = (value: string) => (value.match(/\.(\d+)(?:Z|[+-]\d{2}:\d{2})$/)?.[1] ?? '').padEnd(9, '0')
  return fraction(left.updated_at) > fraction(right.updated_at)
}

type TerminalHandler = (operation: FileOperation, previous?: FileOperation) => void
const operationsKey: InjectionKey<{ store: ReturnType<typeof createFileOperations>; listeners: Set<TerminalHandler> }> = Symbol('workspace-operations')

export function provideFileOperations(workerScope: () => string = () => '') {
  const listeners = new Set<TerminalHandler>()
  const { removeFailure } = useTaskNotifications()
  const store = createFileOperations((operation, previous) => listeners.forEach(listener => listener(operation, previous)), workerScope, removeFailure)
  provide(operationsKey, { store, listeners })
  return store
}

export function useFileOperations(onTerminal: TerminalHandler) {
  const shared = inject(operationsKey, null)
  if (!shared) return createFileOperations(onTerminal)
  shared.listeners.add(onTerminal)
  onBeforeUnmount(() => shared.listeners.delete(onTerminal))
  return shared.store
}

function createFileOperations(onTerminal: TerminalHandler, workerScope: () => string = () => '', removeFailure?: (taskId: string) => void) {
  const operations = ref<FileOperation[]>([])
  const activeOperations = computed(() => operations.value.filter(isActiveOperation))
  const activeFileTasks = computed(() => activeOperations.value.filter(operation => !isBackgroundOperation(operation)))
  const elevatedWorkInProgress = ref(false)
  const elevationScope = ref<string>()
  const announcedTerminalStates = new Set<string>()
  let historyRevision = 0
  let requestNumber = 0
  let lastAppliedRequest = 0
  let reconciliationTimer: ReturnType<typeof setInterval> | undefined
  let refreshTimer: ReturnType<typeof setTimeout> | undefined
  let refreshPending = false
  let reconciling = false
  let disposed = false
  const pendingFailureReports = ref(api.hasPendingUploadFailures())

  watch(workerScope, () => {
    historyRevision++
    operations.value = operations.value.filter(operation => !isBackgroundOperation(operation))
  }, { flush: 'sync' })

  // WebSocket delivery is best effort. Reconcile while work is active so a
  // dropped terminal event cannot leave any kind of task pending indefinitely.
  watch(() => !!workerScope() || elevatedWorkInProgress.value || activeOperations.value.length > 0 || operations.value.some(operation => operation.client_failure || operation.undo_available || (operation.elevated && !operation.elevation_ended)) || pendingFailureReports.value, active => {
    if (reconciliationTimer !== undefined) clearInterval(reconciliationTimer)
    reconciliationTimer = active ? setInterval(reconcile, 5000) : undefined
  }, { immediate: true })
  onBeforeUnmount(() => {
    disposed = true
    if (reconciliationTimer !== undefined) clearInterval(reconciliationTimer)
    if (refreshTimer !== undefined) clearTimeout(refreshTimer)
  })

  function requestReconciliation() {
    refreshPending = true
    scheduleRefresh()
  }

  function scheduleRefresh() {
    if (!disposed && refreshPending && !reconciling && refreshTimer === undefined) {
      refreshTimer = setTimeout(reconcile, 250)
    }
  }

  async function reconcile() {
    if (disposed || reconciling) return
    if (refreshTimer !== undefined) clearTimeout(refreshTimer)
    refreshTimer = undefined
    refreshPending = false
    reconciling = true
    try { await load() } finally {
      reconciling = false
      scheduleRefresh()
    }
  }

  async function load() {
    const revision = historyRevision
    const request = ++requestNumber
    const idsBeforeLoad = new Set(operations.value.map(operation => operation.id))
    try {
      const { operations: loaded, elevatedWorkInProgress: inProgress, elevationScope: scope } = await api.operations()
      if (disposed || revision !== historyRevision || request < lastAppliedRequest) return
      lastAppliedRequest = request
      elevatedWorkInProgress.value = inProgress ?? false
      elevationScope.value = scope
      const current = new Map(operations.value.map(operation => [operation.id, operation]))
      const loadedIds = new Set(loaded.map(operation => operation.id))
      operations.value = retainOperations([
        ...operations.value.filter(operation => !idsBeforeLoad.has(operation.id) && !loadedIds.has(operation.id)),
        ...loaded.map(operation => {
          const existing = current.get(operation.id)
          if (existing && !acceptUpdate(operation, existing)) return existing
          resetAnnouncements(operation, existing)
          return operation
        }),
      ])
      for (const operation of operations.value) {
        const previous = current.get(operation.id)
        if (previous && isActiveOperation(previous)) announceTerminal(operation, previous)
      }
    } catch {
      // Operation history is supplementary; realtime updates can still populate it.
    } finally {
      pendingFailureReports.value = api.hasPendingUploadFailures()
    }
  }

  function update(operation: FileOperation) {
    if (isBackgroundOperation(operation) && !!operation.elevated !== !!workerScope()) return
    operation = api.reconcileUploadFailure(operation)
    const previous = operations.value.find(item => item.id === operation.id)
    if (operation.client_failure && previous && previous.attempt_id === operation.attempt_id) {
      if (terminalStates.includes(previous.state) && !previous.client_failure) return
      // A lost HTTP response may trail a newer WebSocket progress update.
      // Fail that same attempt using its newest progress, without clock guesses.
      if (previous.state === 'running') operation = api.reconcileUploadFailure(previous)
    }
    if (previous && !acceptUpdate(operation, previous)) return
    resetAnnouncements(operation, previous)
    operations.value = retainOperations([operation, ...operations.value.filter(item => item.id !== operation.id)])
    announceTerminal(operation, previous)
  }

  function acceptUpdate(operation: FileOperation, previous: FileOperation) {
    if (updatedAfter(previous, operation)) return false
    if (previous.client_failure && previous.attempt_id === operation.attempt_id && isActiveOperation(operation)) return false
    if (terminalStates.includes(previous.state) && !terminalStates.includes(operation.state)) {
      return previous.kind === 'upload' && operation.kind === 'upload' && isActiveOperation(operation) && updatedAfter(operation, previous)
    }
    return true
  }

  function resetAnnouncements(operation: FileOperation, previous?: FileOperation) {
    if (previous && terminalStates.includes(previous.state) && isActiveOperation(operation)) {
      for (const state of terminalStates) announcedTerminalStates.delete(`${operation.id}:${state}`)
    }
  }

  function announceTerminal(operation: FileOperation, previous?: FileOperation) {
    if (previous?.state === operation.state || !terminalStates.includes(operation.state)) return
    const terminalKey = `${operation.id}:${operation.state}`
    if (announcedTerminalStates.has(terminalKey)) return
    announcedTerminalStates.add(terminalKey)
    onTerminal(operation, previous)
  }

  async function start(kind: 'copy' | 'move' | 'delete' | 'extract' | 'archive' | 'compress' | 'calculate_size', sources: string[], destination?: string, options?: OperationOptions) {
    const scope = workerScope()
    const operation = await api.startOperation(kind, sources, destination, options, kind === 'calculate_size' ? scope || 'normal' : undefined)
    if (!isBackgroundOperation(operation) || scope === workerScope()) update(operation)
    return operation
  }

  async function retryElevated(request: FileOperationRequest, scope: string, failedTaskId?: string) {
    if (!scope || workerScope() !== scope) throw new ApiError('Elevated access has ended. Elevate again to retry.', 409, 'worker_scope_changed')
    const operation = await api.startOperationRequest(request, scope)
    if (failedTaskId) removeFailure?.(failedTaskId)
    update(operation)
    return operation
  }

  async function startExtractions(sources: string[], destination: string | null, layout: 'separate_directories' | 'here', existingFiles: 'skip' | 'overwrite', deleteArchive: boolean, scope?: string) {
    const result = await api.startExtractions(sources, destination, layout, existingFiles, deleteArchive, scope)
    for (const operation of result.operations) update(operation)
    return result.operations
  }

  async function reorder(id: string, direction: 'up' | 'down') {
    await api.reorderOperation(id, direction)
    await load()
  }

  async function undo(id: string) {
    const operation = await api.undoOperation(id)
    update(operation)
    await load()
    return operation
  }

  async function clearHistory() {
    const result = await api.clearOperationHistory()
    historyRevision++
    operations.value = operations.value.filter(operation => isActiveOperation(operation) || isBackgroundOperation(operation))
    return result.removed
  }

  async function removeHistory(id: string) {
    await api.removeOperationHistory(id)
    historyRevision++
    operations.value = operations.value.filter(operation => operation.id !== id)
  }

  function forgetRemovedJobHistory(removed: JobHistoryRef[]) {
    const versions = new Map(removed.filter(job => job.kind !== 'video_thumbnail').map(job => [job.id, job.updated_at]))
    if (!versions.size) return
    historyRevision++
    operations.value = operations.value.filter(operation =>
      !isBackgroundOperation(operation) || isActiveOperation(operation) || versions.get(operation.id) !== operation.updated_at,
    )
  }

  return { operations, activeOperations, activeFileTasks, elevatedWorkInProgress, elevationScope, load, requestReconciliation, update, start, retryElevated, startExtractions, reorder, undo, clearHistory, removeHistory, forgetRemovedJobHistory }
}
