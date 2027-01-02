<script setup lang="ts">
import { computed, nextTick, onBeforeUnmount, ref, watch } from 'vue'
import { useToast } from 'primevue/usetoast'
import ArchivePasswordDialog from '@/components/ArchivePasswordDialog.vue'
import ConflictDialog from '@/components/ConflictDialog.vue'
import OperationsPanel from '@/components/OperationsPanel.vue'
import TasksDialog from '@/components/TasksDialog.vue'
import { api, ApiError } from '@/api/client'
import { useAppConfirm } from '@/composables/useAppConfirm'
import { useExplorerWorkspace } from '@/composables/useExplorerWorkspace'
import { canDiscardUpload, useFileOperations } from '@/composables/useFileOperations'
import { useTaskNotifications } from '@/composables/useTaskNotifications'
import type { ConflictDecision, FileOperation, JobHistoryRef, VideoThumbnailJob } from '@/types/files'
import { downloadURL } from '@/utils/download'
import { isBackgroundOperation, isMaintenanceJob } from '@/utils/workItems'
import { taskElevationRequest, type ElevationRequest } from '@/utils/elevation'

const props = defineProps<{ username: string; elevated: boolean; workerScope: string; canElevate: boolean }>()
const emit = defineEmits<{ refreshSession: []; requestElevation: [request: ElevationRequest] }>()
const workspace = useExplorerWorkspace()
const toast = useToast()
const { add: notifyTask, dismiss: dismissTaskNotifications } = useTaskNotifications()
onBeforeUnmount(dismissTaskNotifications)
const confirm = useAppConfirm()
const activePane = computed(() => workspace.panes.get(workspace.activePane.value))
const operationsVisible = workspace.operationsVisible
const thumbnailJobs = workspace.thumbnailJobs
const taskViewStorageKey = computed(() => `webfile-tasks-v1:normal:${props.username}`)

const {
  operations,
  activeFileTasks,
  load: loadOperations,
  update: updateOperation,
  retryElevated,
  reorder: reorderFileOperation,
  undo: undoFileOperation,
  clearHistory: clearFinishedOperations,
  removeHistory: removeFinishedOperation,
  forgetRemovedJobHistory,
} = useFileOperations(onOperationTerminal)

function requestTaskElevation(operation: FileOperation) {
  const recipe = operation.elevation_retry
  const request = taskElevationRequest(operation, recipe ? async scope => {
    try {
      await retryElevated(recipe, scope, operation.id)
      if (recipe.kind !== 'calculate_size') workspace.signalTaskAdded()
    } catch (err) {
      showError(err, 'Could not retry task')
    }
  } : undefined)
  if (request) emit('requestElevation', request)
}

const extractPasswordVisible = ref(false)
const extractPasswordOperationId = ref('')
const extractPasswordError = ref('')
const passwordBusy = ref(false)
const shownPasswordRequests = new Set<string>()
const archiveName = ref('')
const extractPasswordDialogClosed = ref(true)
const pendingPasswordTerminal = ref<FileOperation | null>(null)
const conflictVisible = ref(false), conflictBusy = ref(false), conflictError = ref(''), conflictOperationId = ref('')
const shownConflicts = new Set<string>()

const conflictOperation = computed(() => operations.value.find(operation => operation.id === conflictOperationId.value && operation.state === 'awaiting_input' && operation.input)
  ?? operations.value.find(operation => operation.state === 'awaiting_input' && operation.input) ?? null)
watch(conflictOperation, operation => {
  if (!operation?.input) { conflictVisible.value = false; return }
  if (!shownConflicts.has(`${operation.id}:${operation.input.revision}`)) openConflict(operation)
})
function openConflict(operation: FileOperation) {
  if (!operation.input) return
  shownConflicts.add(`${operation.id}:${operation.input.revision}`)
  conflictOperationId.value = operation.id; conflictError.value = ''; conflictVisible.value = true
}
async function resolveConflict(decision: ConflictDecision) {
  const operation = conflictOperation.value
  if (!operation || conflictBusy.value) return
  conflictBusy.value = true; conflictError.value = ''
  try {
    await api.resolveConflict(operation.id, decision)
    await loadOperations()
  } catch (err) {
    conflictError.value = err instanceof Error ? err.message : String(err)
    await loadOperations()
  } finally { conflictBusy.value = false }
}
async function cancelConflictTask() {
  const operation = conflictOperation.value
  if (!operation || conflictBusy.value) return
  conflictBusy.value = true; conflictError.value = ''
  try { await api.cancelOperation(operation.id); await loadOperations() }
  catch (err) { conflictError.value = err instanceof Error ? err.message : String(err) }
  finally { conflictBusy.value = false }
}

watch(operationsVisible, visible => {
  if (!visible) return
  workspace.taskAttention.value = false
  void loadOperations()
})

watch(workspace.tasksVisible, visible => {
  if (!visible) return
  void loadOperations()
  void workspace.loadThumbnailJobs()
})

watch(() => props.workerScope, () => { void loadOperations() })

function openTaskHistory(event: MouseEvent) {
  if (event.currentTarget instanceof HTMLElement) event.currentTarget.focus({ preventScroll: true })
  workspace.tasksRequestedTab.value = 'history'
  workspace.tasksVisible.value = true
}

function revealJobItem(path: string) {
  if (!activePane.value) return
  workspace.tasksVisible.value = false
  void activePane.value.revealItem(path)
}

function forgetRemovedJobs(removed: JobHistoryRef[]) {
  forgetRemovedJobHistory(removed)
  workspace.thumbnails.forgetRemovedJobHistory(removed)
}

async function cancelThumbnailJob(id: string, scope: string) {
  try {
    await workspace.thumbnails.cancel(scope, id)
  } catch (err) {
    if (err instanceof ApiError && err.code === 'worker_scope_changed') emit('refreshSession')
    showError(err, 'Could not cancel thumbnail')
  }
}

function reorderOperation(id: string, direction: 'up' | 'down') {
	void reorderFileOperation(id, direction).catch(err => showError(err, 'Could not reorder operation'))
}

async function toggleOperationPause(operation: FileOperation, scope?: string) {
  try {
    const updated = await api.setOperationPaused(operation.id, !operation.paused, scope)
    if (!scope || scope === props.workerScope) updateOperation(updated)
  }
  catch (err) {
    if (err instanceof ApiError && err.code === 'worker_scope_changed') emit('refreshSession')
    if (operation.state === 'queued') showError(err, operation.paused ? 'Could not release hold' : 'Could not hold task')
    else showError(err, operation.paused ? 'Could not resume task' : 'Could not pause task')
  }
}

async function toggleThumbnailPause(job: VideoThumbnailJob, scope: string) {
  try {
    const updated = await api.setThumbnailJobPaused(scope, job.id, !job.paused)
    if (scope === props.workerScope) workspace.thumbnails.update(updated)
  } catch (err) {
    if (err instanceof ApiError && err.code === 'worker_scope_changed') emit('refreshSession')
    showError(err, job.paused ? 'Could not resume thumbnail' : 'Could not pause thumbnail')
  }
}

async function startQueuedTask(operation: FileOperation) {
  const scope = props.workerScope
  try {
    const started = await api.startQueuedTask(operation.id)
    if (!isBackgroundOperation(started) || scope === props.workerScope) updateOperation(started)
  }
  catch (err) { showError(err, 'Could not start task') }
}

async function cancelOperation(id: string) {
  try {
    const task = operations.value.find(operation => operation.id === id)
    // The directory socket only controls its own worker's tasks.
    if (props.elevated || task?.elevated || !activePane.value?.cancelRealtimeOperation(id)) {
      await api.cancelOperation(id)
      await loadOperations()
    }
    return true
  } catch (err) {
    showError(err, 'Could not cancel operation')
    return false
  }
}

function requestOperationCancellation(operation: FileOperation) {
  const source = operation.sources?.length === 1
    ? operation.sources[0].split('/').pop()
    : `${operation.sources?.length ?? 0} items`
  const task = `${operationLabel(operation.kind)} ${source ?? ''}`.trim()
  const cleanupPolicy = operation.cleanup_policy?.trim()
  confirm.require({
    header: `Cancel ${task}?`,
    message: cleanupPolicy || 'The task will stop as soon as possible.',
    icon: 'pi pi-exclamation-triangle',
    rejectLabel: 'Continue running',
    acceptLabel: 'Cancel task',
    acceptProps: { severity: 'danger' },
    accept: () => cancelOperation(operation.id),
  })
}

function requestOperationUndo(operation: FileOperation) {
  confirm.require({
    header: `Undo ${operation.kind}?`,
    message: operation.kind === 'copy'
      ? 'Remove the copied items? Undo checks for later changes and keeps the originals. This action can only be attempted once.'
      : 'Move the transferred items back to their original locations, including changes made inside moved folders? Existing files will be kept. This action can only be attempted once.',
    icon: 'pi pi-undo',
    rejectLabel: 'Cancel',
    acceptLabel: 'Undo',
    accept: async () => {
      try {
        await undoFileOperation(operation.id)
        workspace.signalTaskAdded()
      } catch (err) {
        showError(err, 'Could not start undo')
        return false
      }
    },
  })
}

function clearOperationHistory() {
  confirm.require({
    header: 'Clear task history',
    message: 'Clear all finished file tasks and their Undo actions? Active tasks and job history will be kept.',
    icon: 'pi pi-exclamation-triangle',
    rejectLabel: 'Cancel',
    acceptLabel: 'Clear history',
    acceptProps: { severity: 'danger' },
    accept: async () => {
      try {
        const removed = await clearFinishedOperations()
        toast.add({ severity: 'success', summary: removed === 1 ? '1 task removed' : `${removed} tasks removed`, life: 2500 })
      } catch (err) {
        showError(err, 'Could not clear task history')
        return false
      }
    },
  })
}

function removeOperationHistory(operation: FileOperation) {
  const discardUpload = canDiscardUpload(operation)
  confirm.require({
    header: discardUpload ? 'Discard partial upload' : 'Remove task from history',
    message: discardUpload ? 'Discard the uploaded part and remove the task from history? You can then upload the file from the beginning.' : 'Remove this task from history? This also removes its Undo action. Your files stay in place.',
    icon: 'pi pi-exclamation-triangle',
    rejectLabel: 'Cancel',
    acceptLabel: discardUpload ? 'Discard partial upload' : 'Remove',
    acceptProps: { severity: 'danger' },
    accept: async () => {
      try {
        await removeFinishedOperation(operation.id)
      } catch (err) {
        showError(err, discardUpload ? 'Could not discard partial upload' : 'Could not remove task from history')
        return false
      }
    },
  })
}

function downloadOperation(operation: FileOperation) {
  const sourceName = operation.sources?.[0]?.split('/').pop() || 'folder'
  downloadURL(api.operationDownloadUrl(operation.id), `${sourceName}.zip`)
}

async function submitExtractionPassword(password: string) {
  const operationId = extractPasswordOperationId.value
  if (!operationId || passwordBusy.value) return
  extractPasswordError.value = ''
  passwordBusy.value = true
  try {
    await api.submitOperationPassword(operationId, password)
    extractPasswordVisible.value = false
    await loadOperations()
  } catch (err) {
    if (extractPasswordOperationId.value === operationId) {
      extractPasswordVisible.value = true
    }
    showError(err, 'Could not submit archive password')
  } finally {
    passwordBusy.value = false
    restorePasswordPrompt()
  }
}

function awaitingPassword(operation: FileOperation) {
  return operation.kind === 'extract' && operation.state === 'awaiting_input' && operation.phase === 'awaiting_password'
}

function passwordRequestKey(operation: FileOperation) {
  return `${operation.id}:${operation.updated_at}:${operation.message}`
}

function restorePasswordPrompt() {
  if (passwordBusy.value) return
  const waitingOperations = operations.value.filter(awaitingPassword)
  const current = waitingOperations.find(operation => operation.id === extractPasswordOperationId.value)
  // Keep the current archive in focus when another task requests a password.
  if (extractPasswordVisible.value && current) {
    showPasswordPrompt(current)
    return
  }
  const waiting = waitingOperations.find(operation => !shownPasswordRequests.has(passwordRequestKey(operation)))
  if (waiting) showPasswordPrompt(waiting)
  else if (extractPasswordOperationId.value) extractPasswordVisible.value = false
}

// Only accepted store updates may control the dialog. HTTP responses can arrive
// after newer WebSocket events, and updateOperation rejects those stale states.
watch(operations, restorePasswordPrompt)

function showPasswordPrompt(operation: FileOperation) {
  shownPasswordRequests.add(passwordRequestKey(operation))
  extractPasswordDialogClosed.value = false
  pendingPasswordTerminal.value = null
  extractPasswordOperationId.value = operation.id
  extractPasswordError.value = operation.message?.startsWith('Incorrect') ? operation.message : ''
  archiveName.value = operation.sources?.[0]?.split('/').pop() ?? 'archive'
  extractPasswordVisible.value = true
}

function reopenPasswordPrompt(operation: FileOperation) {
  const current = operations.value.find(item => item.id === operation.id)
  if (current && awaitingPassword(current) && !passwordBusy.value) showPasswordPrompt(current)
}

async function cancelPasswordPrompt() {
  const id = extractPasswordOperationId.value
  extractPasswordVisible.value = false
  extractPasswordError.value = ''
  if (id) await cancelOperation(id)
}

function showOperationTerminalToast(operation: FileOperation) {
  if (isMaintenanceJob(operation)) return
  if (operation.state === 'completed') {
    const incompleteTransfer = ['copy', 'move', 'undo_move'].includes(operation.kind) &&
      (operation.skipped_sources?.length || operation.diagnostics?.some(item => item.warning))
    const detail = operation.kind === 'extract'
      ? operation.message?.replace(/^Extracted \d+ files(?: · |$)/, '')
        .replace(/^skipped \d+ existing files\b/, 'skipped existing files')
        .replace(/^./, letter => letter.toUpperCase())
      : operation.message
    notifyTask({ severity: incompleteTransfer ? 'warn' : 'success',
      summary: `${operationLabel(operation.kind)} ${incompleteTransfer ? 'completed with warnings' : 'complete'}`,
      detail: detail || undefined, life: incompleteTransfer ? 6000 : 2500 })
  } else if (operation.state === 'failed') {
    if (operation.kind === 'upload' && !workspace.claimUploadFailureNotice(operation.attempt_id, operation.error)) return
    notifyTask({ taskId: operation.id, severity: 'error', summary: `${operationLabel(operation.kind)} failed`, detail: operation.error, life: 6000 })
  }
}

function onOperationTerminal(operation: FileOperation) {
  if (operation.id === extractPasswordOperationId.value && !extractPasswordDialogClosed.value) {
    pendingPasswordTerminal.value = operation
  } else {
    showOperationTerminalToast(operation)
  }
}

async function onArchivePasswordAfterHide() {
  await nextTick()
  extractPasswordDialogClosed.value = true
  if (!pendingPasswordTerminal.value) return
  showOperationTerminalToast(pendingPasswordTerminal.value)
  pendingPasswordTerminal.value = null
}

function showError(err: unknown, summary = 'Operation failed') {
  toast.add({ severity: 'error', summary, detail: err instanceof Error ? err.message : String(err), life: 5000 })
}

function capitalize(value: string) {
  return value ? value[0].toUpperCase() + value.slice(1) : value
}

function operationLabel(value: string) {
  return capitalize(value.replaceAll('_', ' '))
}
</script>

<template>
  <ConflictDialog v-model:visible="conflictVisible" :operation="conflictOperation" :busy="conflictBusy" :error="conflictError"
    @submit="resolveConflict" @cancel="cancelConflictTask" />
  <ArchivePasswordDialog v-model:visible="extractPasswordVisible" :archive-name="archiveName" :busy="passwordBusy" :error="extractPasswordError"
    @submit="submitExtractionPassword" @dismiss="extractPasswordVisible = false" @cancel="cancelPasswordPrompt" @after-hide="onArchivePasswordAfterHide" />
  <OperationsPanel v-model:visible="operationsVisible" :operations="activeFileTasks"
    @pause="toggleOperationPause" @start-task="startQueuedTask" @cancel="requestOperationCancellation"
    @password="reopenPasswordPrompt" @resolve="openConflict" @reorder="reorderOperation" @open-history="openTaskHistory" />
  <TasksDialog :key="taskViewStorageKey" v-model:visible="workspace.tasksVisible.value"
    :storage-key="taskViewStorageKey" :requested-tab="workspace.tasksRequestedTab.value" :operations="operations" :thumbnails="thumbnailJobs"
    :worker-scope="workerScope" :current-path="activePane?.path.value ?? '/'" :show-hidden="activePane?.showHidden.value ?? false"
    :hide-inaccessible="workspace.preferences.value?.hide_inaccessible ?? false"
    :can-elevate="canElevate" @request-elevation="requestTaskElevation"
    @job-started="updateOperation" @management-changed="workspace.refreshPaneListings" @refresh-session="emit('refreshSession')"
    @undo="requestOperationUndo" @start-job="startQueuedTask" @cancel-job="requestOperationCancellation" @cancel-thumbnail="cancelThumbnailJob"
    @pause-job="toggleOperationPause" @pause-thumbnail="toggleThumbnailPause"
    @thumbnail-retried="workspace.thumbnails.update" @show-job-item="revealJobItem"
    @refresh-thumbnails="workspace.loadThumbnailJobs" @removed-job-history="forgetRemovedJobs"
    @clear-history="clearOperationHistory" @remove-history="removeOperationHistory" @download="downloadOperation" />
</template>
