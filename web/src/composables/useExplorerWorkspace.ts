import { inject, nextTick, onBeforeUnmount, ref, shallowReactive, shallowRef, type InjectionKey, type Ref } from 'vue'
import { api } from '@/api/client'
import type { FileEntry } from '@/types/files'
import { createThumbnailJobs } from '@/composables/useThumbnailJobs'
import type { UserPreferences } from '@/preferences'

export type PaneId = 'left' | 'right'
export type TransferMode = 'copy' | 'move'
export const fileDragType = 'application/x-webfile-items'
export type PaneController = {
  path: Ref<string>
  showHidden: Ref<boolean>
  canHide: () => boolean
  locationFile: () => string | null
  replaceLocation: (file: string | null, startSplit?: boolean) => void
  startAt: (path: string) => void
  rememberLocation: () => void
  focus: () => void
  revealItem: (path: string) => Promise<void>
  markFolderSizesChanged: (path: string) => void
  refreshListing: () => void
  cancelRealtimeOperation: (id: string) => boolean
  snapshot: () => { path: string; entries: FileEntry[]; singleRootPath: string } | null
}

export function createExplorerWorkspace(workerScope: () => string) {
  const preferences = shallowRef<UserPreferences | null>(null)
  const thumbnails = createThumbnailJobs(workerScope)
  const operationsVisible = ref(false)
  const taskAttention = ref(false)
  const panes = shallowReactive(new Map<PaneId, PaneController>())
  const uploadFailureNotices = new Set<string>()
  let preferenceWrites: Promise<unknown> = Promise.resolve()
  let uploadTail: Promise<void> = Promise.resolve()
  let disposed = false
  onBeforeUnmount(() => { disposed = true; api.abandonUploads() })
  return {
    split: ref(false),
    activePane: ref<PaneId>('left'),
    panes,
    clipboard: ref<{ mode: TransferMode; paths: string[] } | null>(null),
    drag: shallowRef<{ token: string; entries: FileEntry[] } | null>(null),
    operationsVisible,
    tasksVisible: ref(false),
    tasksRequestedTab: ref<'history' | 'jobs' | null>(null),
    settingsVisible: ref(false),
    taskAttention,
    thumbnailJobs: thumbnails.jobs,
    thumbnails,
    preferences,
    refreshPaneListings() {
      for (const pane of panes.values()) pane.refreshListing()
    },
    claimUploadFailureNotice(attempt: string | undefined, message: string | undefined) {
      if (!attempt || !message) return true
      const notice = `${attempt}:${message}`
      if (uploadFailureNotices.has(notice)) return false
      uploadFailureNotices.add(notice)
      return true
    },
    async loadThumbnailJobs() {
      try {
        await thumbnails.load()
      } catch {
        // Realtime updates or the next dialog open will retry.
      }
    },
    async signalTaskAdded() {
      if (operationsVisible.value) return
      taskAttention.value = false
      await nextTick()
      if (!operationsVisible.value) taskAttention.value = true
    },
    enqueueUpload(run: () => Promise<void>) {
      const transfer = uploadTail.catch(() => undefined).then(() => {
        if (disposed) return
        return run()
      })
      uploadTail = transfer
      return transfer
    },
    savePreferences(snapshot: UserPreferences) {
      preferences.value = { ...snapshot }
      const write = preferenceWrites.catch(() => undefined).then(() => {
        if (disposed) throw new Error('Workspace is closed')
        return api.savePreferences(snapshot)
      })
      preferenceWrites = write
      return write
    },
    toggleSplit: () => {},
  }
}

export const explorerWorkspaceKey: InjectionKey<ReturnType<typeof createExplorerWorkspace>> = Symbol('explorer-workspace')
export function useExplorerWorkspace() { return inject(explorerWorkspaceKey)! }

export function dropMode(event: Pick<DragEvent, 'ctrlKey' | 'shiftKey'>): TransferMode {
  return event.ctrlKey && !event.shiftKey ? 'copy' : 'move'
}

export function acceptsFileDrop(event: DragEvent) {
  return [...(event.dataTransfer?.types ?? [])].some(type => type === 'Files' || type === fileDragType)
}
