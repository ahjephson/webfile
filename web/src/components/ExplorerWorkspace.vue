<script setup lang="ts">
import { computed, onBeforeUnmount, onMounted, provide, ref, watch } from 'vue'
import Button from 'primevue/button'
import AboutDialog from '@/components/AboutDialog.vue'
import FileExplorer from '@/components/FileExplorer.vue'
import WorkspaceTasks from '@/components/WorkspaceTasks.vue'
import { api, type HealthStatus } from '@/api/client'
import { createExplorerWorkspace, explorerWorkspaceKey, type PaneId } from '@/composables/useExplorerWorkspace'
import { provideFileOperations } from '@/composables/useFileOperations'
import { isActiveThumbnailJob, isBackgroundOperation } from '@/utils/workItems'
import type { ElevationRequest } from '@/utils/elevation'

const props = defineProps<{
  username: string
  showLogout: boolean
  elevationAvailable: boolean
  elevated: boolean
  elevationExpiresAt?: string
  sessionExpired?: boolean
}>()
const emit = defineEmits<{ logout: []; requestElevation: [request?: ElevationRequest]; refreshSession: []; connectionLost: [] }>()
const workerScope = computed(() => props.elevated && !props.sessionExpired ? props.elevationExpiresAt ?? 'elevated' : '')
const workspace = createExplorerWorkspace(() => workerScope.value || 'normal')
const aboutVisible = ref(false)
const build = ref<HealthStatus | null>(null)
const buildRequest = new AbortController()
provide(explorerWorkspaceKey, workspace)
const { activeOperations } = provideFileOperations(() => workerScope.value)
watch(workerScope, () => workspace.thumbnails.resetScope(), { flush: 'sync' })
const jobCount = computed(() => activeOperations.value.filter(isBackgroundOperation).length +
  workspace.thumbnailJobs.value.filter(job => !job.scan_parent && isActiveThumbnailJob(job)).length)
const layoutKey = `webfile-workspace:${props.username}`
const rightMounted = ref(false)
const ratio = ref(50)
const leadingPane = ref<PaneId>('left')
const paneOrder = computed<PaneId[]>(() => [leadingPane.value, leadingPane.value === 'left' ? 'right' : 'left'])
const host = ref<HTMLElement | null>(null)
const narrowViewport = window.matchMedia('(max-width: 639px)')
const stacked = ref(narrowViewport.matches)
const updateOrientation = () => { stacked.value = narrowViewport.matches }
onMounted(() => narrowViewport.addEventListener('change', updateOrientation))
onMounted(() => {
  void api.health(buildRequest.signal).then(value => { build.value = value }).catch(() => undefined)
})
onBeforeUnmount(() => narrowViewport.removeEventListener('change', updateOrientation))
onBeforeUnmount(() => buildRequest.abort())
watch(() => props.sessionExpired, expired => {
  if (!expired) return
  aboutVisible.value = false
  workspace.tasksVisible.value = false
})

function openJobs(event: MouseEvent) {
  if (event.currentTarget instanceof HTMLElement) event.currentTarget.focus({ preventScroll: true })
  workspace.tasksRequestedTab.value = 'jobs'
  workspace.tasksVisible.value = true
}
try {
  const saved = JSON.parse(sessionStorage.getItem(layoutKey) ?? 'null')
  if (saved) {
    workspace.split.value = saved.split === true
    workspace.activePane.value = saved.active === 'right' ? 'right' : 'left'
    leadingPane.value = workspace.split.value ? (saved.leading === 'right' ? 'right' : 'left') : workspace.activePane.value
    ratio.value = Math.max(20, Math.min(80, Number(saved.ratio) || 50))
    rightMounted.value = workspace.split.value || workspace.activePane.value === 'right'
  }
} catch { /* A new tab starts with one pane. */ }

watch([workspace.split, workspace.activePane, ratio, leadingPane], () => {
  try { sessionStorage.setItem(layoutKey, JSON.stringify({ split: workspace.split.value, active: workspace.activePane.value, ratio: ratio.value, leading: leadingPane.value })) }
  catch { /* Browsing also works when storage is unavailable. */ }
})

workspace.toggleSplit = () => {
  const active = workspace.activePane.value
  const other: PaneId = active === 'left' ? 'right' : 'left'
  const current = workspace.panes.get(active)
  const sibling = workspace.panes.get(other)
  if (!current) return
  const file = current.locationFile()
  if (workspace.split.value) {
    if (sibling?.canHide() === false) return
    workspace.split.value = false
    current.replaceLocation(file)
  } else {
    leadingPane.value = active
    rightMounted.value = true
    workspace.split.value = true
    sibling?.startAt(current.path.value)
    current.replaceLocation(file, true)
    sibling?.replaceLocation(null)
  }
  for (const pane of workspace.panes.values()) pane.rememberLocation()
}

function resize(event: PointerEvent) {
  const divider = event.currentTarget as HTMLElement
  divider.setPointerCapture(event.pointerId)
  divider.addEventListener('pointermove', move)
  divider.addEventListener('pointerup', stop, { once: true })
  divider.addEventListener('pointercancel', stop, { once: true })
  function move(next: PointerEvent) {
    const box = host.value?.getBoundingClientRect()
    if (!box) return
    const value = stacked.value ? (next.clientY - box.top) / box.height : (next.clientX - box.left) / box.width
    ratio.value = Math.max(20, Math.min(80, value * 100))
  }
  function stop() {
    divider.removeEventListener('pointermove', move)
    divider.removeEventListener('pointerup', stop)
    divider.removeEventListener('pointercancel', stop)
  }
}

function resizeKey(event: KeyboardEvent) {
  const delta = ['ArrowLeft', 'ArrowUp'].includes(event.key) ? -5 : ['ArrowRight', 'ArrowDown'].includes(event.key) ? 5 : 0
  if (!delta && event.key !== 'Home' && event.key !== 'End') return
  event.preventDefault()
  ratio.value = event.key === 'Home' ? 20 : event.key === 'End' ? 80 : Math.max(20, Math.min(80, ratio.value + delta))
}

onBeforeUnmount(() => { workspace.drag.value = null })
</script>

<template>
  <section class="flex h-full min-h-0 flex-col bg-zinc-950" aria-label="File workspace">
    <div id="webfile-workspace-toolbar" class="shrink-0" />
    <div ref="host" class="webfile-panes flex min-h-0 flex-1" :data-split="workspace.split.value">
      <template v-for="(pane, index) in paneOrder" :key="pane">
        <FileExplorer
          v-if="pane === 'left' || rightMounted" v-show="workspace.split.value || workspace.activePane.value === pane"
          v-bind="props" :pane-id="pane" :pane-position="index === 0 ? 'left' : 'right'" :pane-visible="workspace.split.value || workspace.activePane.value === pane"
          :pane-label="!workspace.split.value ? 'File pane' : stacked ? (index === 0 ? 'Top pane' : 'Bottom pane') : (index === 0 ? 'Left pane' : 'Right pane')"
          class="min-w-0" :style="{ flex: workspace.split.value && index === 0 ? `0 0 calc(${ratio}% - 4px)` : '1 1 0%' }"
          @logout="emit('logout')" @request-elevation="emit('requestElevation', $event)" @refresh-session="emit('refreshSession')"
          @connection-lost="emit('connectionLost')"
        />
        <div v-if="workspace.split.value && index === 0" class="webfile-pane-divider shrink-0 bg-zinc-800 hover:bg-sky-600 focus:bg-sky-600"
          role="separator" tabindex="0" aria-label="Resize panes" :aria-orientation="stacked ? 'horizontal' : 'vertical'"
          aria-valuemin="20" aria-valuemax="80" :aria-valuenow="Math.round(ratio)"
          @pointerdown="resize" @keydown="resizeKey" />
      </template>
    </div>
    <footer aria-label="Application information" class="flex shrink-0 items-center justify-between gap-2 border-t border-zinc-800 bg-zinc-900 px-3">
      <span class="truncate text-xs text-zinc-400">{{ build ? `WebFile ${build.version}` : 'WebFile' }}</span>
      <div class="flex shrink-0 items-center gap-1">
        <Button size="small" severity="secondary" text aria-haspopup="dialog" :aria-label="`Jobs (${jobCount} active or queued)`" @click="openJobs">
          <i class="pi pi-cog" aria-hidden="true" />
          <span>Jobs</span>
          <span class="webfile-status-neutral rounded-full px-1.5 text-xs tabular-nums" data-job-count>{{ jobCount }}</span>
        </Button>
        <Button label="About" icon="pi pi-id-card" size="small" severity="secondary" text aria-haspopup="dialog" @click="aboutVisible = true" />
      </div>
    </footer>
    <WorkspaceTasks :username="username" :elevated="elevated" :worker-scope="workerScope || 'normal'"
      :can-elevate="elevationAvailable && !elevated && !sessionExpired" @request-elevation="emit('requestElevation', $event)"
      @refresh-session="emit('refreshSession')" />
    <AboutDialog v-model:visible="aboutVisible" :build="build" :elevated="elevated" />
  </section>
</template>

<style scoped>
.webfile-pane-divider { width: 8px; cursor: col-resize; touch-action: none; }
@media (max-width: 639px) {
  .webfile-panes { flex-direction: column; }
  .webfile-pane-divider { width: 100%; height: 8px; cursor: row-resize; }
}
</style>
