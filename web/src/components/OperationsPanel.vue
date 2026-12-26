<script setup lang="ts">
import { computed, onBeforeUnmount, ref, useId, watch } from 'vue'
import Button from 'primevue/button'
import Drawer from 'primevue/drawer'
import Menu from 'primevue/menu'
import type { MenuItem } from 'primevue/menuitem'
import OperationDetails from './OperationDetails.vue'
import type { FileOperation } from '@/types/files'
import { operationLabel as label, operationStateLabel as stateLabel } from '@/utils/workItems'
import { useOverlayFocus } from '@/utils/modalFocus'

const props = defineProps<{
  visible: boolean
  operations: FileOperation[]
}>()
const { rememberOpener, restoreFocus } = useOverlayFocus(() => props.visible)

const emit = defineEmits<{
  pause: [operation: FileOperation]
  'start-task': [operation: FileOperation]
  'update:visible': [value: boolean]
  cancel: [operation: FileOperation]
  reorder: [id: string, direction: 'up' | 'down']
  'open-history': [event: MouseEvent]
  resolve: [operation: FileOperation]
  password: [operation: FileOperation]
}>()

const activeTasks = computed(() => [...props.operations].sort((a, b) => {
  if (a.state === 'queued' && b.state === 'queued') return (a.queue_position ?? Number.MAX_SAFE_INTEGER) - (b.queue_position ?? Number.MAX_SAFE_INTEGER)
  if (a.state === 'queued') return 1
  if (b.state === 'queued') return -1
  return Date.parse(a.started_at) - Date.parse(b.started_at)
}))
const maxQueuePositions = computed(() => {
  let normal = 0, elevated = 0
  for (const task of activeTasks.value) {
    if (task.elevated) elevated = Math.max(elevated, task.queue_position ?? 0)
    else normal = Math.max(normal, task.queue_position ?? 0)
  }
  return { normal, elevated }
})
const mixedQueue = computed(() => maxQueuePositions.value.normal > 0 && maxQueuePositions.value.elevated > 0)
const queueMenuId = useId()
const queueMenu = ref<InstanceType<typeof Menu> | null>(null)
const queueMenuOperationId = ref<string | null>(null)

function supportsPause(operation: FileOperation) {
  return !operation.elevation_ended && operation.cancellable && ['copy', 'move', 'delete', 'extract', 'archive', 'compress', 'upload', 'undo_copy', 'undo_move'].includes(operation.kind)
}

const queueActions = computed<MenuItem[]>(() => {
  const operation = props.operations.find(item => item.id === queueMenuOperationId.value)
  if (operation?.state !== 'queued' || operation.elevation_ended) return []

  const actions: MenuItem[] = []
  if (operation.kind !== 'upload' && !operation.paused) {
    actions.push({ label: 'Start now', icon: 'pi pi-play', command: () => emit('start-task', operation) })
  }
  if (supportsPause(operation)) {
    actions.push({
      label: operation.paused ? 'Release hold' : 'Hold',
      icon: operation.paused ? 'pi pi-lock-open' : 'pi pi-lock',
      command: () => emit('pause', operation),
    })
  }
  return actions
})

function toggleQueueMenu(event: MouseEvent, operation: FileOperation) {
  const trigger = event.currentTarget as HTMLElement
  // A touch can finish scrolling the drawer just as the button is activated.
  // Let that scroll settle before PrimeVue starts watching for scroll to dismiss.
  requestAnimationFrame(() => {
    if (!props.visible || !trigger.isConnected) return
    queueMenuOperationId.value = operation.id
    queueMenu.value?.toggle(event, trigger)
  })
}

watch(queueActions, actions => {
  if (!actions.length) queueMenu.value?.hide()
})
watch(() => props.visible, visible => {
  if (!visible) queueMenuOperationId.value = null
})

const activeExpanded = ref(true)
const taskPanelContent = ref<HTMLElement | null>(null)
let indeterminateFrame: number | null = null

watch(() => props.visible, visible => {
  if (visible) startIndeterminateProgress()
  else stopIndeterminateProgress()
}, { immediate: true, flush: 'post' })

onBeforeUnmount(stopIndeterminateProgress)


function startIndeterminateProgress() {
  if (indeterminateFrame !== null) return
  indeterminateFrame = window.requestAnimationFrame(updateIndeterminateProgress)
}

function stopIndeterminateProgress() {
  if (indeterminateFrame !== null) window.cancelAnimationFrame(indeterminateFrame)
  indeterminateFrame = null
}

function updateIndeterminateProgress(timestamp: number) {
  const duration = 1100
  const linearProgress = timestamp % duration / duration
  const easedProgress = linearProgress < 0.5
    ? 2 * linearProgress * linearProgress
    : 1 - Math.pow(-2 * linearProgress + 2, 2) / 2
  taskPanelContent.value?.style.setProperty('--webfile-indeterminate-offset', `${-120 + 440 * easedProgress}%`)
  indeterminateFrame = window.requestAnimationFrame(updateIndeterminateProgress)
}

function percent(operation: FileOperation): number | null {
  if (operation.progress_total <= 0) return null
  return Math.max(0, Math.min(100, operation.progress_done / operation.progress_total * 100))
}

function transferNotice(operation: FileOperation): string {
  if (operation.paused) return ''
  if (operation.state !== 'running' || !['copy', 'move'].includes(operation.kind)) return ''
  if (!['copying', 'flushing', 'publishing', 'removing_source'].includes(operation.phase ?? '')) return ''
  if (operation.bytes_total > 0 && operation.bytes_done >= operation.bytes_total) return 'Finishing…'
  if (operation.bytes_per_second === 0) return 'Waiting for disk…'
  return ''
}


function phaseLabel(operation: FileOperation) {
  const value = operation.paused ? stateLabel(operation) : operation.phase?.replaceAll('_', ' ') ?? stateLabel(operation)
  return `${value.charAt(0).toUpperCase()}${value.slice(1)}`
}

function formatBytes(bytes: number): string {
  if (bytes < 1024) return `${bytes} B`
  const units = ['KiB', 'MiB', 'GiB', 'TiB']
  let value = bytes / 1024
  let index = 0
  while (value >= 1024 && index < units.length - 1) {
    value /= 1024
    index++
  }
  return `${value.toFixed(value >= 10 ? 1 : 2)} ${units[index]}`
}

function formatProgress(operation: FileOperation): string {
  if (operation.progress_unit === 'percent') return `${Math.round(operation.progress_done)}%`
  if (operation.progress_unit === 'bytes') {
    const progress = `${formatBytes(operation.progress_done)} / ${formatBytes(operation.progress_total)}`
    if (operation.state === 'running' && !operation.paused && (operation.kind === 'upload' || ['copying', 'flushing', 'publishing', 'removing_source'].includes(operation.phase ?? '')) && operation.bytes_per_second != null && Number.isFinite(operation.bytes_per_second) && operation.bytes_per_second >= 0) {
      return `${progress} · ${formatBytes(operation.bytes_per_second)}/s`
    }
    return progress
  }
  if (operation.progress_unit === 'items') {
    const progress = operation.progress_total > 0 ? `${operation.progress_done} / ${operation.progress_total} items` : `${operation.progress_done} items`
    if (operation.kind === 'compress' && operation.state === 'running' && operation.bytes_done > 0) return `${progress} · ${formatBytes(operation.bytes_done)} read`
    const rate = operation.items_per_second
    if (operation.state === 'running' && !operation.paused && rate != null && Number.isFinite(rate) && rate >= 0) {
      const speed = rate > 0 && rate < 0.01 ? '<0.01' : rate.toLocaleString(undefined, { maximumFractionDigits: rate < 1 ? 2 : 1 })
      return `${progress} · ${speed} items/s`
    }
    return progress
  }
  if (operation.kind === 'copy' || operation.kind === 'move') return ''
  return phaseLabel(operation)
}

function etaLabel(operation: FileOperation): string {
  const value = operation.eta_seconds
  if (operation.state !== 'running' || operation.paused || operation.progress_total <= 0 || operation.progress_done >= operation.progress_total || value == null || !Number.isFinite(value) || value <= 0) return ''
  const seconds = Math.ceil(value)
  if (seconds < 60) return `About ${seconds}s remaining`
  const minutes = Math.ceil(seconds / 60)
  if (minutes < 60) return `About ${minutes}m remaining`
  const hours = Math.floor(minutes / 60)
  if (hours < 24) return `About ${hours}h ${minutes % 60}m remaining`
  return `About ${Math.floor(hours / 24)}d ${hours % 24}h remaining`
}

</script>

<template>
  <Drawer :visible="visible" position="right" header="Tasks" aria-label="Tasks" :style="{ width: 'min(32rem, 94vw)' }"
    @show="rememberOpener" @after-hide="restoreFocus" @update:visible="emit('update:visible', $event)">
    <Menu
      :id="queueMenuId" ref="queueMenu" popup :model="queueActions" :base-z-index="1100" aria-label="More task actions"
      :pt="{ list: { onKeydown: (event: KeyboardEvent) => { if (event.key === 'Escape') event.stopPropagation() } }, transition: { css: false } }"
      @hide="queueMenuOperationId = null"
    />
    <div ref="taskPanelContent">
      <div v-if="!activeTasks.length" class="py-12 text-center text-sm text-zinc-500">No active or queued file tasks.</div>

      <section v-if="activeTasks.length" aria-labelledby="active-tasks-heading">
        <h3 id="active-tasks-heading" class="mb-2">
          <button
            class="flex items-center gap-2 rounded px-1 py-1 text-xs font-semibold uppercase tracking-wide text-zinc-500 hover:bg-zinc-800"
            :aria-expanded="activeExpanded"
            aria-controls="active-tasks-content"
            :aria-label="`${activeExpanded ? 'Collapse' : 'Expand'} Active (${activeTasks.length})`"
            @click="activeExpanded = !activeExpanded"
          >
            <i class="pi text-[0.65rem]" :class="activeExpanded ? 'pi-chevron-down' : 'pi-chevron-right'" />
            <span>Active</span>
            <span class="rounded-full bg-zinc-800 px-1.5 py-0.5 text-[0.65rem] tabular-nums text-zinc-300">{{ activeTasks.length }}</span>
          </button>
        </h3>
        <div v-if="activeExpanded" id="active-tasks-content" class="space-y-3">
          <article v-for="operation in activeTasks" :key="operation.id" class="rounded-lg border p-3" :class="operation.state === 'running' && !operation.paused ? 'webfile-task-processing' : 'border-zinc-800 bg-zinc-900/60'" :data-task-state="operation.paused ? stateLabel(operation) : operation.state">
            <div class="flex items-start gap-3">
              <div class="min-w-0 flex-1">
                <div class="truncate text-sm font-medium">{{ label(operation) }}</div>
                <span v-if="operation.elevated" class="webfile-status-warning inline-block rounded px-1.5 py-0.5 text-xs">Elevated</span>
                <p v-if="operation.elevation_ended && operation.state === 'running'" class="mt-1 text-xs text-zinc-500">Finishing after elevated access expired</p>
                <div v-if="operation.state !== 'queued' || !operation.paused" class="mt-1 truncate text-xs text-zinc-500">{{ operation.message || phaseLabel(operation) }}</div>
              </div>
              <span class="webfile-status-processing rounded px-2 py-0.5 text-xs capitalize">{{ stateLabel(operation) }}</span>
              <Button v-if="operation.input && operation.state === 'awaiting_input'" :label="operation.input.category === 'missing_source' ? 'Review missing item' : 'Review conflict'" size="small" severity="warn" @click="emit('resolve', operation)" />
            </div>
            <div class="mt-3">
              <div v-if="operation.state === 'queued'" class="flex items-center justify-between gap-3 text-xs text-zinc-500">
                <span>{{ operation.kind === 'upload' ? 'Waiting to upload' : mixedQueue ? 'Waiting to start' : `Queue position ${operation.queue_position}` }}</span>
                <div class="flex flex-wrap items-center justify-end gap-1">
                  <Button v-if="operation.kind !== 'upload' && !operation.elevation_ended" v-tooltip.top="'Move up'" icon="pi pi-arrow-up" size="small" severity="secondary" text :disabled="(operation.queue_position ?? 0) <= 1" :aria-label="`Move ${label(operation)} up`" @click="emit('reorder', operation.id, 'up')" />
                  <Button v-if="operation.kind !== 'upload' && !operation.elevation_ended" v-tooltip.top="'Move down'" icon="pi pi-arrow-down" size="small" severity="secondary" text :disabled="(operation.queue_position ?? 0) >= maxQueuePositions[operation.elevated ? 'elevated' : 'normal']" :aria-label="`Move ${label(operation)} down`" @click="emit('reorder', operation.id, 'down')" />
                  <Button label="Cancel" size="small" severity="secondary" text @click="emit('cancel', operation)" />
                  <Button
                    v-if="!operation.elevation_ended && (supportsPause(operation) || (operation.kind !== 'upload' && !operation.paused))" v-tooltip.top="'More actions'"
                    icon="pi pi-ellipsis-v" size="small" severity="secondary" text aria-haspopup="menu" :aria-controls="queueMenuId"
                    :aria-label="`More actions for ${label(operation)}`" :aria-expanded="queueMenuOperationId === operation.id"
                    @click="toggleQueueMenu($event, operation)"
                  />
                </div>
              </div>
              <div v-else-if="percent(operation) !== null && (operation.state === 'running' || operation.kind === 'delete')" class="h-2 overflow-hidden rounded bg-zinc-800" role="progressbar" :aria-label="`${label(operation)} progress`" :aria-valuenow="percent(operation) ?? undefined" :aria-valuetext="formatProgress(operation)" aria-valuemin="0" aria-valuemax="100">
                <div class="h-full bg-sky-600 transition-[width]" :style="{ width: `${percent(operation)}%` }" />
              </div>
              <div v-else-if="!operation.paused && ['delete', 'compress'].includes(operation.kind) && percent(operation) === null" class="h-2 overflow-hidden rounded bg-zinc-800" role="progressbar" :aria-label="`${label(operation)} progress`" :aria-valuetext="formatProgress(operation)">
                <div class="webfile-indeterminate h-full w-1/3 rounded bg-sky-600" />
              </div>
              <div v-else class="flex items-center gap-2 text-xs text-zinc-500" role="status" :aria-label="`${label(operation)} ${phaseLabel(operation)}`">
                <i class="pi text-xs" :class="operation.paused ? 'pi-pause' : 'pi-spinner motion-safe:animate-spin'" aria-hidden="true" />
                <span>{{ formatProgress(operation) }}</span>
              </div>
              <div v-if="operation.state !== 'queued'" class="mt-2 flex items-center justify-between gap-3 text-xs text-zinc-500">
                <Button v-if="!operation.elevation_ended && operation.kind === 'extract' && operation.state === 'awaiting_input' && operation.phase === 'awaiting_password'" label="Enter password" icon="pi pi-key" size="small" severity="secondary" outlined @click="emit('password', operation)" />
                <span v-else-if="operation.progress_total > 0 || (['delete', 'compress'].includes(operation.kind) && operation.progress_unit === 'items')">{{ formatProgress(operation) }}</span>
                <span v-else />
                <Button v-if="supportsPause(operation) && ['preparing', 'running', 'awaiting_input'].includes(operation.state)" :label="operation.paused ? 'Resume' : 'Pause'" :icon="operation.paused ? 'pi pi-play' : 'pi pi-pause'" :aria-label="`${operation.paused ? 'Resume' : 'Pause'} ${label(operation)}`" size="small" severity="secondary" text @click="emit('pause', operation)" />
                <Button v-if="operation.cancellable" label="Cancel" size="small" severity="secondary" text @click="emit('cancel', operation)" />
              </div>
              <p v-if="transferNotice(operation)" class="mt-1 text-xs text-zinc-400" role="status">{{ transferNotice(operation) }}</p>
              <p v-if="etaLabel(operation)" class="mt-1 text-xs text-zinc-400" role="status" data-task-eta>{{ etaLabel(operation) }}</p>
            </div>
            <OperationDetails :operation="operation" class="mt-2" />
          </article>
        </div>
      </section>

    </div>
    <template #footer>
      <Button label="Task history and jobs" icon="pi pi-history" size="small" severity="secondary" outlined aria-haspopup="dialog" @click="emit('open-history', $event)" />
    </template>
  </Drawer>
</template>
