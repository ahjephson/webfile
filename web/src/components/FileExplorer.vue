<script setup lang="ts">
import { computed, defineAsyncComponent, nextTick, onBeforeUnmount, onMounted, provide, ref, shallowRef, watch } from 'vue'
import { thumbnailSettingsKey } from '@/preferences'
import Button from 'primevue/button'
import ContextMenu from 'primevue/contextmenu'
import InputText from 'primevue/inputtext'
import Menu from 'primevue/menu'
import ProgressSpinner from 'primevue/progressspinner'
import SplitButton from 'primevue/splitbutton'
import { useAppConfirm } from '@/composables/useAppConfirm'
import { useToast } from 'primevue/usetoast'
import { api, ApiError, type PreparedUpload } from '@/api/client'
import { appPath } from '@/base'
import type { CompressionOptions, FileDetails, FileEntry, FileOperation, FileOperationRequest, SearchRequest } from '@/types/files'
import { resolvedTheme, setTheme, themeMode, type ThemeMode } from '@/theme'
import { defaultPreferences, normalizePreferences, type UserPreferences } from '@/preferences'
import { isEntryVisible } from '@/utils/entryVisibility'
import { hasOpenModal } from '@/utils/modalFocus'
import { fileVisualForPath } from '@/utils/fileVisual'
import { downloadURL } from '@/utils/download'
import { isFilesystemPermissionError, taskElevationRequest, type ElevationRequest } from '@/utils/elevation'
import { sortEntries, type SortField, type SortDirection } from '@/utils/sorting'
import { isArchiveName, firstArchiveVolume } from '@/utils/archives'
import type { ListingScrollPosition } from '@/utils/listingScroll'
import SettingsDialog from '@/components/SettingsDialog.vue'
import Dialog from '@/components/AppDialog.vue'
import SearchDialog from '@/components/SearchDialog.vue'
import CompressionDialog from '@/components/CompressionDialog.vue'
import { useRealtime } from '@/composables/useRealtime'
import { useFilePreview } from '@/composables/useFilePreview'
import { useExplorerSelection } from '@/composables/useExplorerSelection'
import { useMarqueeSelection } from '@/composables/useMarqueeSelection'
import { searchOptionsKey, useExplorerNavigation } from '@/composables/useExplorerNavigation'
import { useFileOperations } from '@/composables/useFileOperations'
import { useFilenameSearch } from '@/composables/useFilenameSearch'
import NewDocumentDialog from '@/components/NewDocumentDialog.vue'
import NameDialog from '@/components/NameDialog.vue'
import ExtractDialog from '@/components/ExtractDialog.vue'
import DestinationDialog from '@/components/DestinationDialog.vue'
import { isActiveOperation } from '@/utils/workItems'
import DetailsDialog from '@/components/DetailsDialog.vue'
import FilePreview from '@/components/FilePreview.vue'
import VirtualFileList from '@/components/VirtualFileList.vue'
import VirtualFileGrid from '@/components/VirtualFileGrid.vue'
import { useExplorerWorkspace, fileDragType, dropMode, type PaneId } from '@/composables/useExplorerWorkspace'

const EditorDialog = defineAsyncComponent(() => import('@/components/EditorDialog.vue'))
const editorDialog = ref<{ confirmDiscard: () => boolean; currentPath: string } | null>(null)

type ViewMode = 'list' | 'grid'
type GridSize = 'small' | 'medium' | 'large'
type TransferMode = 'copy' | 'move'
const props = defineProps<{
  username: string
  showLogout: boolean
  elevationAvailable: boolean
  elevated: boolean
  elevationExpiresAt?: string
  sessionExpired?: boolean
  paneId: PaneId
  panePosition: PaneId
  paneLabel: string
  paneVisible: boolean
}>()

const workspace = useExplorerWorkspace()
const isPrimary = props.paneId === 'left'
const isActive = computed(() => workspace.activePane.value === props.paneId)
const canRequestElevation = computed(() => props.elevationAvailable && !props.elevated && !props.sessionExpired)
const currentFolderSelected = ref(false)
const otherPane = computed(() => workspace.panes.get(props.paneId === 'left' ? 'right' : 'left'))
const otherPath = computed(() => workspace.split.value ? otherPane.value?.path.value ?? '' : '')
function activatePane() { workspace.activePane.value = props.paneId }

const emit = defineEmits<{
  logout: []
  requestElevation: [request?: ElevationRequest]
  refreshSession: []
  connectionLost: []
}>()
const toast = useToast()
const confirm = useAppConfirm()

const {
  readSessionPath,
  readSessionState,
  readHashPath,
  readHashFile,
  readHashSearch,
  shouldNormalizeHash,
  writeHash: writeRawPathHash,
  goToPathInHistory,
  goBackToFileFolder,
  goBackFromSearch,
  storePath: storeSessionPath,
  clearPath: clearSessionPath,
  storeState: storeExplorerState,
} = useExplorerNavigation(props.username, props.paneId, () => workspace.split.value, () => isActive.value)
const currentPath = ref(readHashPath() ?? readSessionPath(otherPane.value?.path.value ?? '/'))
const restoredExplorerState = readSessionState()
const singleRootPath = ref('')
const restoredStateMatchesPath = restoredExplorerState.directory === currentPath.value
// Listings are immutable snapshots. Per-entry reactive proxies are costly for
// very large folders; changes replace the snapshot instead.
const entries = shallowRef<FileEntry[]>([])
let loadedDirectoryPath = ''
let loadedDirectoryElevated = props.elevated
let listingShareable = false
const loading = ref(false)
const error = ref('')
const directoryAccessDenied = ref(false)
const search = ref('')
const filterVisible = ref(false)
const recursiveSearchVisible = ref(false)
const { request: searchRequest, results: searchResults, busy: searchBusy, message: searchMessage, error: searchError, scanned: searchScanned, skipped: searchSkipped, start: runSearch, cancel: cancelSearch, close: closeSearch } = useFilenameSearch()
const viewingSearch = computed(() => searchRequest.value !== null)
const viewEntries = computed(() => viewingSearch.value ? [...searchResults.value].sort((a, b) => a.name.localeCompare(b.name, undefined, { numeric: true }) || a.path.localeCompare(b.path)) : entries.value)
function startSearch(request: SearchRequest) {
  const wasSearch = viewingSearch.value
  showSearch(request)
  writePathHash(currentPath.value, wasSearch)
}
function showSearch(request: SearchRequest) {
  recursiveSearchVisible.value = false
  rememberDirectoryScroll(currentPath.value)
  search.value = ''; clearSelection(); clearFocus(); loading.value = false
  void runSearch(request)
}
function exitSearch() {
  if (goBackFromSearch()) return
  clearSearchView()
  writePathHash(currentPath.value, true)
  void refresh(true)
}
function clearSearchView() {
  closeSearch(); search.value = ''; clearSelection(); clearFocus()
}
function refreshView() {
  if (searchRequest.value) showSearch(searchRequest.value)
  else void refresh(true)
}
async function revealItem(path: string, missingMessage = 'This item is no longer available.', scroll = true) {
  recursiveSearchVisible.value = false
  const lastSlash = path.lastIndexOf('/')
  if (path.slice(lastSlash + 1).startsWith('.')) showHidden.value = true
  navigateTo(path.slice(0, lastSlash) || '/')
  if (!await refresh(false)) return
  if (!entries.value.some(current => current.path === path)) { showError(new Error(missingMessage)); return }
  focusedPath.value = path; replaceSelection([path])
  if (detailsVisible.value) detailsPath.value = path
  if (scroll) void nextTick(scrollFocusedIntoView)
  return true
}
async function locateSearchResult(entry: FileEntry, open = false) {
  if (await revealItem(entry.path, 'This search result is no longer available', !open) && open) await openEntry(entry)
}
const filterInput = ref<any>(null)
const selectionControlsVisible = ref(false)
const {
  selectedPaths,
  focusedPath,
  anchorPath,
  toggle: toggleSelection,
  clear: clearSelectionState,
  replace: replaceSelection,
} = useExplorerSelection(
  restoredStateMatchesPath ? restoredExplorerState.selectedPaths : [],
  restoredStateMatchesPath ? restoredExplorerState.focusedPath : '',
)
const viewMode = ref<ViewMode>('list')
const gridSize = ref<GridSize>('medium')
const showHidden = ref(false)
const sortField = ref<SortField>('name')
const sortDirection = ref<SortDirection>('asc')
const sortMenu = ref<any>(null)
const paneOverflowMenu = ref<any>(null)
const sortItems = computed(() => [
  ...(['name', 'modified', 'size', 'type'] as SortField[]).map(field => ({
    label: `Sort by ${field}`, class: sortField.value === field ? 'webfile-sort-selected' : undefined,
    command: () => chooseSort(field, sortDirection.value),
  })),
  { separator: true },
  ...(['asc', 'desc'] as SortDirection[]).map(direction => ({
    label: direction === 'asc' ? 'Ascending' : 'Descending',
    class: sortDirection.value === direction ? 'webfile-sort-selected' : undefined,
    command: () => chooseSort(sortField.value, direction),
  })),
])
function chooseSort(field: SortField, direction?: SortDirection) {
  sortDirection.value = direction ?? (sortField.value === field && sortDirection.value === 'asc' ? 'desc' : 'asc')
  sortField.value = field
  void savePreferences()
  void nextTick(() => scrollFocusedIntoView())
}
const paneOverflowItems = computed(() => [
  { label: 'Folder actions', items: [
    { label: 'Search beneath this folder', icon: 'pi pi-search-plus', disabled: currentPath.value === '/', command: () => { recursiveSearchVisible.value = true } },
    { label: filterVisible.value ? 'Close filter' : 'Filter this folder', icon: 'pi pi-search', command: toggleFilter },
    ...(!viewingSearch.value ? [{ label: showHidden.value ? 'Hide dot files' : 'Show dot files', icon: 'pi pi-eye', command: () => { showHidden.value = !showHidden.value } }] : []),
    { label: 'Select all', icon: 'pi pi-list-check', command: selectAll },
    { label: 'Clear selection', icon: 'pi pi-times', command: clearSelection },
  ] },
  { label: 'Sort files', items: sortItems.value },
])
const gridColumns = ref(1)
const contextMenu = ref<any>(null)
const actionsMenu = ref<any>(null)
const contextEntry = ref<FileEntry | null>(null)
const themeMenu = ref<any>(null)
const listView = ref<InstanceType<typeof VirtualFileList> | null>(null)
const gridView = ref<InstanceType<typeof VirtualFileGrid> | null>(null)
const directoryScrollPositions = new Map<string, ListingScrollPosition>()
let pendingScrollRestorePath = ''
let pendingReturnSelection = ''
const fileViewHost = ref<HTMLElement | null>(null)
const fileViewLayout = ref<HTMLElement | null>(null)
// Leave at least 368px for the file view when Details is docked.
const minimumDockedDetailsWidth = 640
const detailsOverlay = ref(false)
let fileViewResizeObserver: ResizeObserver | null = null
const breadcrumbScroll = ref<HTMLElement | null>(null)
const breadcrumbContent = ref<HTMLElement | null>(null)

const newDocumentVisible = ref(false)
const nameDialogVisible = ref(false)
const nameBusy = ref(false)
const transferBusy = ref(false)
const nameDialogMode = ref<'folder' | 'rename'>('folder')
const editorVisible = ref(false)
const editorPath = ref('')
const editorIsNew = ref(false)
const {
  visible: previewVisible,
  path: previewPath,
  kind: previewKind,
  contentType: previewContentType,
  detect: detectPreview,
  show: showDetectedPreview,
  navigate: navigateDetectedPreview,
  hide: hidePreview,
} = useFilePreview()
const extractVisible = ref(false)
const extractBusy = ref(false)
const destinationVisible = ref(false)
const transferMode = ref<TransferMode>('copy')
const operationsVisible = workspace.operationsVisible
const taskAttention = workspace.taskAttention
const settingsVisible = workspace.settingsVisible
const settingsSaving = ref(false)
const userPreferences = ref<UserPreferences>({ ...defaultPreferences })
provide(thumbnailSettingsKey, computed(() => userPreferences.value.thumbnails))
const pendingVideoThumbnailPaths = ref<Set<string>>(new Set())
const detailsVisible = ref(restoredExplorerState.detailsVisible)
const detailsPath = ref(restoredStateMatchesPath ? restoredExplorerState.detailsPath : currentPath.value)
const detailsChangedPath = ref('')
const detailsSizeRevision = ref(0)
const detailsSizeStaleReason = computed(() => detailsChangedPath.value === detailsPath.value ? 'changed' :
  viewEntries.value.find(entry => entry.path === detailsPath.value)?.size_stale_reason)
watch(detailsPath, () => { detailsChangedPath.value = '' })
const startingFolderSizes = ref(new Set<string>())
const transferEntries = ref<FileEntry[]>([])
const fileClipboard = workspace.clipboard
const renameTarget = ref<FileEntry | null>(null)
const extractTargets = ref<FileEntry[]>([])
const uploadInput = ref<HTMLInputElement | null>(null)
const draggingOver = ref(false)
const dragDestination = ref('')
const folderDropTarget = computed(() => draggingOver.value && dragDestination.value !== currentPath.value ? dragDestination.value : '')
const dragAction = ref<TransferMode>('move')
const dragLabel = computed(() => workspace.drag.value
  ? `${dragAction.value === 'copy' ? 'Copy' : 'Move'} to ${toVisiblePath(dragDestination.value || currentPath.value)}`
  : 'Drop files to upload')
watch(workspace.drag, drag => { if (!drag) draggingOver.value = false })
let invalidateTimer: number | null = null
let sizeFreshnessTimer: number | null = null
let sizeRefreshPoll: number | null = null
let deferredSizeRequest: AbortController | null = null
let refreshRequest = 0
let latestDirectoryRefresh: { path: string; promise: Promise<boolean> } | null = null
let invalidationRefreshRunning = false
let invalidationRefreshPending = false
let largeDirectoryRefreshTimer: number | null = null
let nextLargeDirectoryRefresh = 0
const largeDirectoryThreshold = 10_000
const largeDirectoryRefreshInterval = 5000
let explorerDisposed = false
let terminalRefreshTimer: number | null = null
const uploadBatchFolders = new Map<string, number>()
let acceptedHashLocation: {
  url: string
  state: { webfilePosition?: number } | null
  path: string | null
  file: string | null
} | null = null
let historyRestorePending = false
let hashFileRequest = 0
let breadcrumbResizeObserver: ResizeObserver | null = null
let preferencesLoaded = false
let navigationReady = false
let queuedVideoThumbnailVersions = new Map<string, string>()
let desiredVideoThumbnailEntries: Array<{ path: string; version: string }> = []
let thumbnailBatchRunning = false
let parentHistoryNavigationPending = false
let queuedParentNavigations = 0
let ignoreTouchNavigationUntil = 0
type TaskRetry = { request: FileOperationRequest; failedTaskId: string }
type TaskElevationBatch = { prompted: boolean; waiting: TaskRetry[]; scope?: string; fallback?: FileOperationRequest }
const pendingElevationTasks = new Map<string, TaskElevationBatch>()

const {
  operations,
  activeOperations,
  activeFileTasks,
  elevatedWorkInProgress,
  elevationScope,
  load: loadOperations,
  requestReconciliation,
  update: updateOperation,
  start: startFileOperation,
  retryElevated,
  startExtractions,
} = useFileOperations(onOperationTerminal)

const {
  start: startRealtime,
  stop: stopRealtime,
  setDirectory: setRealtimeDirectory,
  connected: watchConnected,
  cancelOperation: cancelRealtimeOperation,
} = useRealtime({
  onInvalidate: path => {
    for (const pane of workspace.panes.values()) pane.markFolderSizesChanged(path)
    if (path !== currentPath.value) return
    if (invalidateTimer !== null) window.clearTimeout(invalidateTimer)
    invalidateTimer = window.setTimeout(() => {
      invalidateTimer = null
      if (path === currentPath.value) void refreshInvalidatedDirectory()
    }, 120)
  },
  onOperation: updateOperation,
  onOperationsInvalidated: reason => {
    if (reason === 'overflow' || workspace.operationsVisible.value || workspace.tasksVisible.value) requestReconciliation()
  },
  onThumbnailJob: workspace.thumbnails.update,
  onManagedSizes: (scope, paths) => {
    if (!props.paneVisible) return
    const parent = (path: string) => path.slice(0, path.lastIndexOf('/')) || '/'
    const within = (path: string) => path === scope || path.startsWith(`${scope}/`)
    const changed = new Set(paths)
    const affects = (path: string) => paths.length === 0 ? within(path) : changed.has(path)
    if (detailsVisible.value && affects(detailsPath.value)) detailsSizeRevision.value++
    if (viewingSearch.value) {
      for (const entry of searchResults.value) {
        if (entry.is_dir && affects(entry.path)) void updateSearchFolderSize(entry.path)
      }
    } else if (affects(currentPath.value) || (paths.length === 0
      ? parent(scope) === currentPath.value
      : paths.some(path => parent(path) === currentPath.value))) {
      scheduleTerminalRefresh()
    }
  },
  onDisconnected: () => emit('connectionLost'),
  onConnected: () => {
    void loadOperations()
    void workspace.loadThumbnailJobs()
  },
})

const taskBadgeCount = computed(() => activeFileTasks.value.length)
const taskWorkerScope = computed(() => props.elevated ? props.elevationExpiresAt ?? 'elevated' : 'normal')

const filteredEntries = computed(() => {
  const q = search.value.trim().toLocaleLowerCase()
  const visibility = { showHidden: viewingSearch.value ? searchRequest.value!.show_hidden : showHidden.value, hideInaccessible: userPreferences.value.hide_inaccessible }
  const visible = viewEntries.value.filter(entry => {
    if (!isEntryVisible(entry, visibility)) return false
    return !q || entry.name.toLocaleLowerCase().includes(q)
  })
  return sortEntries(visible, sortField.value, sortDirection.value)
})
const marquee = useMarqueeSelection({
  host: fileViewHost,
  layout: () => (viewMode.value === 'grid' ? gridView.value : listView.value)?.marqueeLayout(),
  entries: () => filteredEntries.value,
  selected: () => selectedPaths.value,
  commit: paths => {
    currentFolderSelected.value = false
    selectedPaths.value = paths
    const focus = paths.has(focusedPath.value) ? focusedPath.value : paths.values().next().value ?? ''
    anchorPath.value = focusedPath.value = focus
    if (detailsVisible.value) detailsPath.value = focus || currentPath.value
  },
})
const marqueeRectangle = marquee.rectangle
const listingSelection = computed(() => [...(marquee.preview.value ?? selectedPaths.value)])
watch([viewMode, gridSize, currentPath, () => props.paneVisible, () => props.sessionExpired], marquee.cancel)
const orderedVideoThumbnailEntries = computed(() => viewMode.value !== 'grid' || !userPreferences.value.thumbnails.videos_enabled ? [] : filteredEntries.value
  .filter(entry => !entry.is_dir && entry.can_read !== false && fileVisualForPath(entry.path).kind === 'video')
  .map(entry => ({ path: entry.path, version: `${entry.size}:${entry.modified}` })))

watch([viewMode, orderedVideoThumbnailEntries], ([mode, videoEntries]) => {
  desiredVideoThumbnailEntries = mode === 'grid' ? videoEntries : []
  const desired = new Set(desiredVideoThumbnailEntries.map(entry => entry.path))
  queuedVideoThumbnailVersions = new Map([...queuedVideoThumbnailVersions].filter(([path]) => desired.has(path)))

  const pending = new Set([...pendingVideoThumbnailPaths.value].filter(path => desired.has(path)))
  for (const entry of desiredVideoThumbnailEntries) {
    if (queuedVideoThumbnailVersions.get(entry.path) !== entry.version) pending.add(entry.path)
  }
  pendingVideoThumbnailPaths.value = pending
  void queuePendingVideoThumbnails()
}, { flush: 'pre' })

async function queuePendingVideoThumbnails() {
  if (thumbnailBatchRunning || desiredVideoThumbnailEntries.length === 0) return
  thumbnailBatchRunning = true
  try {
    while (desiredVideoThumbnailEntries.length > 0) {
      const entriesToQueue = [...desiredVideoThumbnailEntries]
      const missing = entriesToQueue.filter(entry => queuedVideoThumbnailVersions.get(entry.path) !== entry.version)
      if (missing.length === 0) return
      try {
        await api.queueVideoThumbnails(missing.map(entry => entry.path))
      } catch {
        // Individual tile requests remain the fallback if batch scheduling fails.
      }

      const current = new Map(desiredVideoThumbnailEntries.map(entry => [entry.path, entry.version]))
      const pending = new Set(pendingVideoThumbnailPaths.value)
      for (const entry of missing) {
        if (current.get(entry.path) !== entry.version) continue
        pending.delete(entry.path)
        queuedVideoThumbnailVersions.set(entry.path, entry.version)
      }
      pendingVideoThumbnailPaths.value = pending
    }
  } finally {
    thumbnailBatchRunning = false
    if (desiredVideoThumbnailEntries.some(entry => queuedVideoThumbnailVersions.get(entry.path) !== entry.version)) {
      void queuePendingVideoThumbnails()
    }
  }
}

const entryPositions = computed(() => new Map(viewEntries.value.map((entry, index) => [entry.path, index])))
const displayedPositions = computed(() => new Map(filteredEntries.value.map((entry, index) => [entry.path, index])))
const selectedEntries = computed(() => [...selectedPaths.value]
  .map(path => entryPositions.value.get(path))
  .filter((index): index is number => index !== undefined)
  .sort((a, b) => a - b)
  .map(index => viewEntries.value[index]))
const selectedOne = computed(() => selectedEntries.value.length === 1 ? selectedEntries.value[0] : null)
const downloadSelection = shallowRef<FileEntry[]>([])
const compression = shallowRef<{ sources: string[]; directory: string; name: string } | null>(null)
const compressionBusy = ref(false)
const canMutate = computed(() => currentPath.value !== '/' && !viewingSearch.value)
const canPaste = computed(() => canMutate.value && Boolean(fileClipboard.value?.paths.length))
const cutPaths = computed(() => fileClipboard.value?.mode === 'move' ? fileClipboard.value.paths : [])
const elevationLabel = computed(() => {
  if (!props.elevationExpiresAt) return 'Elevated access active'
  const expires = new Date(props.elevationExpiresAt)
  if (Number.isNaN(expires.getTime())) return 'Elevated access active'
  return `Elevated until ${expires.toLocaleTimeString([], { hour: '2-digit', minute: '2-digit' })}`
})

const themeItems = computed(() => (['system', 'dark', 'light'] as ThemeMode[]).map(mode => ({
  mode,
  label: mode[0].toUpperCase() + mode.slice(1),
  icon: themeMode.value === mode ? 'pi pi-check' : mode === 'system' ? 'pi pi-palette' : mode === 'dark' ? 'pi pi-moon' : 'pi pi-sun',
})))

const contextItems = computed(() => {
  const clicked = contextEntry.value
  const items = clicked && !selectedPaths.value.has(clicked.path) ? [clicked] : selectedEntries.value
  if (items.length === 0) {
    return fileClipboard.value ? [{ label: 'Paste', icon: 'pi pi-clipboard', disabled: !canPaste.value, command: pasteClipboard }] : []
  }
  const one = items.length === 1 ? items[0] : null
  const containsConfiguredRoot = currentPath.value === '/' && items.length > 0
  const result: Array<{ label?: string; icon?: string; command?: () => void; separator?: boolean; disabled?: boolean }> = []

  if (one) {
    if (!canOpenEntry(one) && canRequestElevation.value) {
      result.push({ label: 'Elevate access…', icon: 'pi pi-shield', command: () => requestElevatedOpen(one) })
      result.push({ separator: true })
    }
    result.push({ label: 'Open', icon: one.is_dir ? 'pi pi-folder-open' : 'pi pi-file-edit', disabled: !canOpenEntry(one), command: () => openEntry(one) })
    if (viewingSearch.value) result.push({ label: 'Show in folder', icon: 'pi pi-folder-open', command: () => locateSearchResult(one) })
    result.push({ label: 'Download', icon: 'pi pi-download', disabled: !one.is_dir && one.can_read === false, command: () => download(one) })
  } else {
    const files = items.filter(item => !item.is_dir && item.can_read !== false)
    if (files.length) result.push({
      label: `Download ${files.length} ${files.length === 1 ? 'file' : 'files'}`,
      icon: 'pi pi-download',
      command: () => {
        if (files.length === 1) void download(files[0])
        else downloadSelection.value = files
      },
    })
  }

  if (items.every(isArchive)) {
    const archiveCount = uniqueArchives(items).length
    const unreadable = items.some(item => item.can_read === false)
    result.push({ label: archiveCount > 1 ? `Extract ${archiveCount} archives…` : 'Extract…', icon: 'pi pi-box', disabled: unreadable, command: () => openExtract(items) })
    const hereLabel = archiveCount > 1 ? `Extract ${archiveCount} archives here` : 'Extract here'
    const besideLabel = archiveCount > 1 ? 'Extract beside each archive' : 'Extract beside archive'
    result.push({ label: viewingSearch.value ? besideLabel : hereLabel, icon: 'pi pi-folder-open', disabled: unreadable, command: () => extractHere(items) })
  }

  if (!containsConfiguredRoot) {
    if (result.length > 0) result.push({ separator: true })
    result.push(
      { label: `Copy${items.length > 1 ? ` ${items.length} items` : ''}`, icon: 'pi pi-copy', command: () => setFileClipboard('copy', items) },
      { label: `Cut${items.length > 1 ? ` ${items.length} items` : ''}`, icon: 'pi pi-file-export', command: () => setFileClipboard('move', items) },
      { label: `Copy${items.length > 1 ? ` ${items.length} items` : ''} to…`, icon: 'pi pi-copy', command: () => openTransfer('copy', items) },
      { label: `Move${items.length > 1 ? ` ${items.length} items` : ''} to…`, icon: 'pi pi-arrow-right', command: () => openTransfer('move', items) },
      { label: 'Compress…', icon: 'pi pi-box', disabled: items.some(item => !canOpenEntry(item)), command: () => openCompression(items) },
    )
    if (workspace.split.value) result.push(
      { label: 'Copy to other pane', icon: 'pi pi-copy', disabled: !otherPath.value || otherPath.value === '/', command: () => { void transferToOtherPane('copy', items) } },
      { label: 'Move to other pane', icon: 'pi pi-arrow-right', disabled: !otherPath.value || otherPath.value === '/', command: () => { void transferToOtherPane('move', items) } },
    )
    if (one) result.push({ label: 'Rename…', icon: 'pi pi-pencil', command: () => openRename(one) })
    result.push({ label: 'Delete', icon: 'pi pi-trash', command: () => deleteEntries(items) })
  }
  if (fileClipboard.value) {
    result.push({ separator: true }, { label: 'Paste', icon: 'pi pi-clipboard', disabled: !canPaste.value, command: pasteClipboard })
  }
  if (one) {
    result.push({ separator: true })
    if (one.is_dir) {
      const pending = startingFolderSizes.value.has(one.path) || activeOperations.value.some(op => op.kind === 'calculate_size' && op.sources?.includes(one.path))
      result.push({ label: pending ? 'Size calculation pending' : 'Calculate size', icon: 'pi pi-calculator',
        disabled: !canOpenEntry(one) || pending, command: () => void calculateSize(one.path) })
    }
    result.push({ label: 'Details', icon: 'pi pi-info-circle', command: () => toggleDetails(one) })
  }
  return result
})

const breadcrumbs = computed(() => {
  const displayRoot = singleRootPath.value || '/'
  if (currentPath.value === '/' || currentPath.value === displayRoot) return [{ name: 'Files', path: displayRoot }]
  const relativePath = singleRootPath.value && currentPath.value.startsWith(`${singleRootPath.value}/`)
    ? currentPath.value.slice(singleRootPath.value.length)
    : currentPath.value
  const parts = relativePath.split('/').filter(Boolean)
  const crumbs = [{ name: 'Files', path: displayRoot }]
  let p = singleRootPath.value
  for (const part of parts) {
    p += `/${part}`
    crumbs.push({ name: part, path: p })
  }
  return crumbs
})

function parentPathFor(path: string): string {
  if (path === '/' || path === singleRootPath.value) return ''
  const parts = path.split('/').filter(Boolean)
  parts.pop()
  const parent = parts.length ? `/${parts.join('/')}` : '/'
  return singleRootPath.value && !parent.startsWith(`${singleRootPath.value}/`) && parent !== singleRootPath.value ? '' : parent
}

const parentPath = computed(() => parentPathFor(currentPath.value))

function updateDetailsLayout(width: number) {
  if (!width) return
  const overlay = width < minimumDockedDetailsWidth
  if (overlay && !detailsOverlay.value && isActive.value && detailsVisible.value && hasOpenModal()) {
    // Resizing the workspace should never put Details above an open dialog.
    detailsVisible.value = false
  }
  detailsOverlay.value = overlay
}

onMounted(async () => {
  const layout = fileViewLayout.value
  if (layout) {
    updateDetailsLayout(layout.clientWidth)
    fileViewResizeObserver = new ResizeObserver(([entry]) => updateDetailsLayout(entry?.contentRect.width ?? 0))
    fileViewResizeObserver.observe(layout)
  }
  workspace.panes.set(props.paneId, {
    path: currentPath, showHidden, canHide: canHidePane, focus: () => fileViewHost.value?.focus(),
    locationFile: () => readInternalHashFile() ?? (previewVisible.value ? previewPath.value : null),
    replaceLocation: (file, startSplit) => writePathHash(currentPath.value, true, file, searchRequest.value, startSplit),
    startAt: startSplitPaneAt,
    rememberLocation: () => rememberHashLocation(),
    revealItem: async path => { await revealItem(path) },
    markFolderSizesChanged, snapshot: directorySnapshot, cancelRealtimeOperation,
    refreshListing: () => {
      if (!props.paneVisible) return
      if (detailsVisible.value) detailsSizeRevision.value++
      if (viewingSearch.value) {
        for (const entry of searchResults.value) {
          if (entry.is_dir) void updateSearchFolderSize(entry.path)
        }
      } else {
        void refreshInvalidatedDirectory()
      }
    },
  })
  sizeFreshnessTimer = window.setInterval(updateFolderSizeAge, 15_000)
  const shared = otherPane.value?.snapshot()
  if (shared) singleRootPath.value = shared.singleRootPath
  else await loadRootLayout()
  currentPath.value = toInternalPath(readHashPath() ?? currentPath.value)
  if (!restoredStateMatchesPath && restoredExplorerState.directory === currentPath.value) {
    replaceSelection(restoredExplorerState.selectedPaths)
    focusedPath.value = restoredExplorerState.focusedPath
    detailsPath.value = restoredExplorerState.detailsPath || currentPath.value
  }
  await nextTick()
  navigationReady = true
  if (props.paneVisible && !props.sessionExpired) startRealtime(currentPath.value)
  breadcrumbResizeObserver = new ResizeObserver(scrollBreadcrumbToEnd)
  if (breadcrumbScroll.value) breadcrumbResizeObserver.observe(breadcrumbScroll.value)
  // Font and icon metrics can change the trail width without resizing its viewport.
  if (breadcrumbContent.value) breadcrumbResizeObserver.observe(breadcrumbContent.value)
  window.addEventListener('keydown', onGlobalKeyDown)
  window.addEventListener('popstate', applyHashPath)
  window.addEventListener('hashchange', applyHashPath)
  const initialPath = currentPath.value
  const initialFile = readInternalHashFile()
  const initialSearch = readHashSearch(initialPath)
  const initialHashRequest = hashFileRequest
  // Record the starting location before the directory listing becomes interactive.
  writePathHash(initialPath, true, initialFile, initialSearch)
  const initialFolderLoad = refresh(true, true)
  await Promise.all([loadPreferences(), loadOperations()])
  const loaded = await initialFolderLoad
  if (explorerDisposed || initialHashRequest !== hashFileRequest || initialPath !== currentPath.value) return
  const fallbackPath = singleRootPath.value || '/'
  if (!loaded && initialPath !== fallbackPath && !(directoryAccessDenied.value && canRequestElevation.value)) {
    clearSessionPath()
    navigateTo(fallbackPath, true)
  } else {
    if (initialSearch) showSearch(initialSearch)
    if (initialFile) await restoreHashFile(initialFile)
  }
})

watch(currentPath, (_path, previousPath) => rememberDirectoryScroll(previousPath), { flush: 'sync' })

watch([currentPath, () => props.paneVisible], ([path, visible], [previousPath, wasVisible]) => {
  if (!navigationReady) return
  if (path !== previousPath) {
    currentFolderSelected.value = false
    clearSelection()
    clearFocus(path)
    search.value = ''
    const childPrefix = path === '/' ? '/' : `${path}/`
    pendingReturnSelection = wasVisible && previousPath.startsWith(childPrefix)
      ? childPrefix + previousPath.slice(childPrefix.length).split('/')[0]
      : ''
  }
  if (!visible || props.sessionExpired || path !== previousPath) {
    if (largeDirectoryRefreshTimer !== null) window.clearTimeout(largeDirectoryRefreshTimer)
    largeDirectoryRefreshTimer = null
    nextLargeDirectoryRefresh = 0
  }
  if (visible && !props.sessionExpired) {
    if (!wasVisible) startRealtime(path)
    else if (path !== previousPath) setRealtimeDirectory(path)
    void refresh(true, !wasVisible)
  } else if (!visible) {
    listingShareable = false
    stopRealtime(); closeSearch()
    invalidationRefreshPending = false
  }
}, { flush: 'post' })

watch(currentPath, () => { void scrollBreadcrumbToEnd() }, { flush: 'post' })

watch(workspace.preferences, preferences => {
  if (preferences && preferencesLoaded) userPreferences.value = { ...preferences }
})

watch(() => props.sessionExpired, expired => {
  if (expired) {
    stopRealtime()
    clearSearchLocation()
  } else if (props.paneVisible) {
    startRealtime(currentPath.value)
    void refresh(true, true)
  }
})

watch(taskWorkerScope, () => {
  if (!navigationReady) return
  hashFileRequest++
  clearSearchLocation()
  stopRealtime()
  if (props.paneVisible && !props.sessionExpired) startRealtime(currentPath.value)
  queuedVideoThumbnailVersions.clear()
  void refresh(true)
})

watch([viewMode, gridSize], () => {
  if (preferencesLoaded) void savePreferences()
  void nextTick(scrollFocusedIntoView)
})

watch(showHidden, () => { if (preferencesLoaded) void savePreferences() })

watch([selectedPaths, focusedPath, detailsVisible, detailsPath], storeSessionExplorerState, { flush: 'sync' })
watch([selectedPaths, focusedPath], () => {
  if (selectedPaths.value.size || focusedPath.value) currentFolderSelected.value = false
}, { flush: 'sync' })
watch([workspace.split, viewingSearch], () => { currentFolderSelected.value = false })

onBeforeUnmount(() => {
  deferredSizeRequest?.abort()
  workspace.panes.delete(props.paneId)
  explorerDisposed = true
  if (invalidateTimer !== null) window.clearTimeout(invalidateTimer)
  if (sizeFreshnessTimer !== null) window.clearInterval(sizeFreshnessTimer)
  if (sizeRefreshPoll !== null) window.clearTimeout(sizeRefreshPoll)
  if (terminalRefreshTimer !== null) window.clearTimeout(terminalRefreshTimer)
  if (largeDirectoryRefreshTimer !== null) window.clearTimeout(largeDirectoryRefreshTimer)
  window.removeEventListener('keydown', onGlobalKeyDown)
  window.removeEventListener('popstate', applyHashPath)
  window.removeEventListener('hashchange', applyHashPath)
  breadcrumbResizeObserver?.disconnect()
  fileViewResizeObserver?.disconnect()
})

async function loadRootLayout() {
  try {
    const result = await api.list('/')
    singleRootPath.value = result.single_root_path ?? ''
  } catch {
    singleRootPath.value = ''
  }
}

function toInternalPath(path: string): string {
  const root = singleRootPath.value
  if (!root || path === root || path.startsWith(`${root}/`)) return path
  return path === '/' ? root : `${root}${path}`
}

function toVisiblePath(path: string): string {
  const root = singleRootPath.value
  if (!root) return path
  if (path === root) return '/'
  return path.startsWith(`${root}/`) ? path.slice(root.length) : path
}

function readInternalHashFile(): string | null {
  const path = readHashFile()
  return path ? toInternalPath(path) : null
}

function writePathHash(path: string, replace = false, file: string | null = null, request = searchRequest.value, startSplit = false) {
  writeRawPathHash(path, replace, file, toVisiblePath(path), request, startSplit)
  rememberHashLocation()
}

function clearSearchLocation() {
  if (!viewingSearch.value) return
  clearSearchView()
  writePathHash(currentPath.value, true, readInternalHashFile())
}

function rememberHashLocation(path = readHashPath(), file = readInternalHashFile()) {
  acceptedHashLocation = { url: window.location.href, state: window.history.state, path, file }
}

function restoreHashLocation() {
  if (!acceptedHashLocation) return
  const targetPosition = acceptedHashLocation.state?.webfilePosition
  const currentPosition = window.history.state?.webfilePosition
  if (typeof targetPosition === 'number' && typeof currentPosition === 'number' && targetPosition !== currentPosition) {
    historyRestorePending = true
    window.history.go(targetPosition - currentPosition)
  } else {
    window.history.replaceState(acceptedHashLocation.state, '', acceptedHashLocation.url)
  }
}

async function scrollBreadcrumbToEnd() {
  await nextTick()
  if (breadcrumbScroll.value) breadcrumbScroll.value.scrollLeft = breadcrumbScroll.value.scrollWidth
}

async function loadPreferences() {
  try {
    const preferences = workspace.preferences.value ?? normalizePreferences(await api.preferences())
    if (!workspace.preferences.value) workspace.preferences.value = preferences
    applyPreferences(workspace.preferences.value ?? preferences)
  } catch {
    // Preferences are non-critical; browsing should still work.
  } finally {
    preferencesLoaded = true
  }
}

function persistPreferences(preferences: UserPreferences) {
  return workspace.savePreferences({ ...preferences })
}

async function savePreferences() {
  try {
    userPreferences.value = currentPreferences()
    await persistPreferences(userPreferences.value)
  } catch {
    // Do not interrupt file work for a preference persistence failure.
  }
}

function currentPreferences(): UserPreferences {
  return {
    ...userPreferences.value,
    sort_field: sortField.value,
    sort_direction: sortDirection.value,
    view_mode: viewMode.value,
    grid_size: gridSize.value,
    show_hidden: showHidden.value,
    theme: themeMode.value,
  }
}

function applyPreferences(preferences: UserPreferences) {
  const wasLoaded = preferencesLoaded
  preferencesLoaded = false
  userPreferences.value = { ...preferences }
  sortField.value = preferences.sort_field
  sortDirection.value = preferences.sort_direction
  viewMode.value = preferences.view_mode
  gridSize.value = preferences.grid_size
  showHidden.value = preferences.show_hidden
  setTheme(preferences.theme)
  preferencesLoaded = wasLoaded
}

async function saveSettings(preferences: UserPreferences, managedSizes?: { scope: string; enabled: boolean }) {
  if (settingsSaving.value) return
  settingsSaving.value = true
  try {
    if (managedSizes) {
      await api.setManagedSizes(managedSizes.scope, managedSizes.enabled)
      workspace.refreshPaneListings()
    }
    const saved = normalizePreferences(await persistPreferences(preferences))
    applyPreferences(saved)
    await workspace.thumbnails.load()
    settingsVisible.value = false
    toast.add({ severity: 'success', summary: 'Settings saved', life: 2000 })
  } catch (err) {
    if (err instanceof ApiError && err.code === 'worker_scope_changed') emit('refreshSession')
    showError(err, 'Could not save settings')
  } finally {
    settingsSaving.value = false
  }
}

function chooseGridSize(size: GridSize) {
  gridSize.value = size
  viewMode.value = 'grid'
}

const gridSizeItems = computed(() => ([
  { label: 'Small tiles', icon: gridSize.value === 'small' ? 'pi pi-check' : undefined, command: () => chooseGridSize('small') },
  { label: 'Medium tiles', icon: gridSize.value === 'medium' ? 'pi pi-check' : undefined, command: () => chooseGridSize('medium') },
  { label: 'Large tiles', icon: gridSize.value === 'large' ? 'pi pi-check' : undefined, command: () => chooseGridSize('large') },
]))

function applyHashPath() {
  void applyHashLocation()
}

async function applyHashLocation() {
  if (!workspace.split.value && !isActive.value) return
  if (historyRestorePending) {
    if (window.location.href !== acceptedHashLocation?.url) return
    historyRestorePending = false
  }
  const path = readHashPath()
  const file = readInternalHashFile()
  const internalPath = path ? toInternalPath(path) : null
  const searchLocation = internalPath ? readHashSearch(internalPath) : null
  const previousSearch = searchRequest.value
  const searchChanged = searchOptionsKey(searchLocation) !== searchOptionsKey(previousSearch) || searchLocation?.path !== previousSearch?.path
  const normalizeHash = shouldNormalizeHash()
  if (workspace.split.value && !path && !file) return
  // Browser history events reach both panes, and a traversal can fire both
  // popstate and hashchange. Leave the editor or preview alone if its URL is unchanged.
  if (!searchChanged && acceptedHashLocation?.path === path && acceptedHashLocation.file === file) {
    if (normalizeHash) writePathHash(currentPath.value, true, file, searchLocation)
    else rememberHashLocation(path, file)
    return
  }
  const request = ++hashFileRequest
  const pathChanged = Boolean(internalPath && internalPath !== currentPath.value)
  if (editorVisible.value && editorDialog.value && (pathChanged || file !== editorDialog.value.currentPath)) {
    if (!editorDialog.value.confirmDiscard()) {
      restoreHashLocation()
      return
    }
    editorVisible.value = false
  }
  rememberHashLocation(path, file)
  if (pathChanged && internalPath) {
    currentPath.value = internalPath
  }
  if (searchChanged) {
    recursiveSearchVisible.value = false
    if (searchLocation) showSearch(searchLocation)
    else {
      clearSearchView()
      if (!pathChanged) void refresh(true)
    }
  }
  if (normalizeHash || path && internalPath && path !== toVisiblePath(internalPath)) {
    writePathHash(internalPath ?? currentPath.value, true, file, searchLocation)
  }
  if (pathChanged && parentHistoryNavigationPending) queueMicrotask(finishParentHistoryNavigation)
  if (!file) {
    hidePreview()
    editorVisible.value = false
    return
  }
  await restoreHashFile(file, request)
}

function storeSessionExplorerState() {
  storeExplorerState({
    directory: currentPath.value,
    selectedPaths: [...selectedPaths.value],
    focusedPath: focusedPath.value,
    detailsVisible: detailsVisible.value,
    detailsPath: detailsPath.value,
  })
}

async function refreshInvalidatedDirectory() {
  invalidationRefreshPending = true
  if (uploadBatchFolders.has(currentPath.value)) return
  if (invalidationRefreshRunning) return
  invalidationRefreshRunning = true
  try {
    while (invalidationRefreshPending && !explorerDisposed) {
      // Leave time for interaction between expensive full-directory rereads.
      // Explicit Refresh still bypasses this background-only coalescing.
      const delay = nextLargeDirectoryRefresh - performance.now()
      if (entries.value.length >= largeDirectoryThreshold && delay > 0) {
        if (largeDirectoryRefreshTimer === null) largeDirectoryRefreshTimer = window.setTimeout(() => {
          largeDirectoryRefreshTimer = null
          void refreshInvalidatedDirectory()
        }, delay)
        break
      }
      invalidationRefreshPending = false
      await refresh(false)
    }
  } finally {
    invalidationRefreshRunning = false
  }
}

function directorySnapshot() {
  if (!listingShareable || !props.paneVisible || !watchConnected.value || loading.value || error.value || loadedDirectoryPath !== currentPath.value || loadedDirectoryElevated !== props.elevated || viewingSearch.value || invalidationRefreshPending || invalidationRefreshRunning || invalidateTimer !== null || terminalRefreshTimer !== null || sizeRefreshPoll !== null) return null
  return { path: currentPath.value, entries: entries.value, singleRootPath: singleRootPath.value }
}

function refresh(showSpinner: boolean, reuseListing = false): Promise<boolean> {
  if (viewingSearch.value) return Promise.resolve(true)
  deferredSizeRequest?.abort()
  deferredSizeRequest = null
  if (showSpinner) {
    rememberDirectoryScroll(currentPath.value)
    pendingScrollRestorePath = currentPath.value
    invalidationRefreshPending = false
    if (largeDirectoryRefreshTimer !== null) window.clearTimeout(largeDirectoryRefreshTimer)
    largeDirectoryRefreshTimer = null
  }
  const request = ++refreshRequest
  const requestedPath = currentPath.value
  const promise = loadDirectory(request, requestedPath, showSpinner, reuseListing)
  latestDirectoryRefresh = { path: requestedPath, promise }
  return promise
}

function waitForLatestDirectoryRefresh(path: string): Promise<boolean> {
  if (explorerDisposed || path !== currentPath.value || viewingSearch.value || latestDirectoryRefresh?.path !== path) return Promise.resolve(false)
  return latestDirectoryRefresh.promise
}

async function loadDirectory(request: number, requestedPath: string, showSpinner: boolean, reuseListing = false): Promise<boolean> {
  if (sizeRefreshPoll !== null) window.clearTimeout(sizeRefreshPoll)
  sizeRefreshPoll = null
  if (showSpinner) loading.value = true
  error.value = ''
  directoryAccessDenied.value = false
  let returnedFolder = ''
  try {
    const shared = reuseListing ? otherPane.value?.snapshot() : null
    const result = shared?.path === requestedPath
      ? { entries: shared.entries, single_root_path: shared.singleRootPath, folder_sizes: undefined }
      : await api.list(requestedPath, true)
    // Callers that select or open an entry must wait until the owning read has
    // applied its listing, even when their own request was superseded.
    if (request !== refreshRequest) return waitForLatestDirectoryRefresh(requestedPath)
    if (explorerDisposed || requestedPath !== currentPath.value || viewingSearch.value) return false
    singleRootPath.value = result.single_root_path ?? ''
    if (requestedPath === '/' && singleRootPath.value && navigationReady) {
      navigateTo(singleRootPath.value, true)
      return true
    }
    entries.value = result.entries
    loadedDirectoryPath = requestedPath
    loadedDirectoryElevated = props.elevated
    listingShareable = props.paneVisible && !result.folder_sizes
    nextLargeDirectoryRefresh = result.entries.length >= largeDirectoryThreshold ? performance.now() + largeDirectoryRefreshInterval : 0
    if (result.folder_sizes?.status === 'deferred') {
      void loadDeferredFolderSizes(request, requestedPath, result.folder_sizes.token)
    }
    scheduleFolderSizePoll(requestedPath)
    const existing = entryPositions.value
    selectedPaths.value = new Set([...selectedPaths.value].filter(path => existing.has(path)))
    if (focusedPath.value && !existing.has(focusedPath.value)) clearFocus(requestedPath)
    if (detailsVisible.value && detailsPath.value !== requestedPath && !existing.has(detailsPath.value)) detailsPath.value = requestedPath
    if (pendingReturnSelection) {
      const child = filteredEntries.value[displayedPositions.value.get(pendingReturnSelection) ?? -1]
      pendingReturnSelection = ''
      if (child?.is_dir) {
        returnedFolder = child.path
        replaceSelection([returnedFolder])
        focusedPath.value = returnedFolder
        anchorPath.value = returnedFolder
        if (detailsVisible.value) detailsPath.value = returnedFolder
      }
    }
    storeSessionPath(requestedPath)
    return true
  } catch (err) {
    if (request !== refreshRequest) return waitForLatestDirectoryRefresh(requestedPath)
    if (!explorerDisposed && requestedPath === currentPath.value) {
      error.value = messageOf(err)
      directoryAccessDenied.value = isFilesystemPermissionError(err)
    }
    return false
  } finally {
    if (request === refreshRequest) {
      loading.value = false
      await nextTick()
      if (request === refreshRequest && requestedPath === currentPath.value && pendingScrollRestorePath === requestedPath && !viewingSearch.value && !error.value) {
        pendingScrollRestorePath = ''
        const position = directoryScrollPositions.get(requestedPath) ?? null
        const view = viewMode.value === 'list' ? listView.value : gridView.value
        await view?.restoreScrollPosition(position)
      }
      if (returnedFolder && request === refreshRequest && requestedPath === currentPath.value && focusedPath.value === returnedFolder) {
        scrollFocusedIntoView()
      }
    }
  }
}

function scheduleFolderSizePoll(path: string) {
  if (sizeRefreshPoll !== null || !entries.value.some(entry => entry.size_refreshing)) return
  sizeRefreshPoll = window.setTimeout(() => {
    sizeRefreshPoll = null
    if (!explorerDisposed && currentPath.value === path && !viewingSearch.value) void refreshInvalidatedDirectory()
  }, 500)
}

async function loadDeferredFolderSizes(request: number, path: string, token: string) {
  const controller = new AbortController()
  deferredSizeRequest = controller
  const elevated = props.elevated
  try {
    const sizes = await api.directoryFolderSizes(token, controller.signal)
    if (controller.signal.aborted || explorerDisposed || request !== refreshRequest ||
      path !== currentPath.value || viewingSearch.value || props.elevated !== elevated || props.sessionExpired) return
    const totals = new Map(sizes.map(size => [size.path, size]))
    entries.value = entries.value.map(entry => {
      const total = entry.is_dir ? totals.get(entry.path) : undefined
      return total ? { ...entry, ...total } : entry
    })
    listingShareable = props.paneVisible
    scheduleFolderSizePoll(path)
  } catch {
    // Folder totals are optional. Keep the directory usable if the token expired or the request was interrupted.
  } finally {
    if (deferredSizeRequest === controller) deferredSizeRequest = null
  }
}

function navigateTo(path: string, replaceHistory = false) {
  const wasSearch = viewingSearch.value
  if (wasSearch) clearSearchView()
  else if (path === currentPath.value) return
  hashFileRequest++
  clearParentNavigationQueue()
  if (path === currentPath.value) {
    writePathHash(path, replaceHistory)
    void refresh(true)
    return
  }
  currentPath.value = path
  writePathHash(path, replaceHistory)
}

function startSplitPaneAt(path: string) {
  hashFileRequest++
  clearParentNavigationQueue()
  hidePreview()
  editorVisible.value = false
  recursiveSearchVisible.value = false
  filterVisible.value = false
  currentPath.value = path
  clearSearchView()
  directoryScrollPositions.clear()
  pendingReturnSelection = ''
}

function navigateHistoryAware(path: string): boolean {
  if (viewingSearch.value) { navigateTo(path); return false }
  if (path === currentPath.value) return false
  if (!workspace.split.value && goToPathInHistory(path)) return true
  navigateTo(path)
  return false
}

function navigateBreadcrumb(path: string) {
  clearParentNavigationQueue()
  if (workspace.split.value && path === currentPath.value && path !== '/' && !viewingSearch.value) {
    selectCurrentFolder()
    return
  }
  navigateHistoryAware(path)
}

function onOperationTerminal(operation: FileOperation) {
  const batch = pendingElevationTasks.get(operation.id)
  if (batch) {
    pendingElevationTasks.delete(operation.id)
    offerTaskElevation(operation, batch)
  }
  if (!props.paneVisible) return
  const folder = (path: string) => path.slice(0, path.lastIndexOf('/')) || '/'
  const paths = [...(operation.sources ?? []), operation.destination].filter((path): path is string => Boolean(path))
  if (operation.kind === 'calculate_size' || operation.kind === 'refresh_folder_sizes') {
    if (operation.kind === 'calculate_size' && operation.state !== 'completed') return
    const source = operation.sources?.[0]
    if (!source) return
    const rollupRoot = operation.size_rollup_root
    const rolledUp = (path: string) => !!rollupRoot && (path === rollupRoot || path.startsWith(`${rollupRoot}/`)) &&
      source.startsWith(`${path}/`)
    if (detailsVisible.value && (detailsPath.value === source || detailsPath.value.startsWith(`${source}/`) || rolledUp(detailsPath.value))) {
      detailsSizeRevision.value++
    }
    if (viewingSearch.value) {
      for (const entry of searchResults.value) {
        if (entry.path === source || rolledUp(entry.path)) void updateSearchFolderSize(entry.path)
      }
    } else if (source === currentPath.value || folder(source) === currentPath.value || currentPath.value.startsWith(`${source}/`) ||
      rolledUp(currentPath.value) || (rollupRoot && folder(rollupRoot) === currentPath.value)) {
      scheduleTerminalRefresh()
    }
    return
  }
  if (!paths.some(path => path === currentPath.value || folder(path) === currentPath.value)) return
  if (operation.kind === 'upload' && uploadBatchFolders.has(currentPath.value)) return
  scheduleTerminalRefresh()
}

function scheduleTerminalRefresh() {
  if (terminalRefreshTimer !== null) window.clearTimeout(terminalRefreshTimer)
  terminalRefreshTimer = window.setTimeout(() => {
    terminalRefreshTimer = null
    if (!explorerDisposed) void refreshInvalidatedDirectory()
  }, 120)
}

function canOpenEntry(entry: FileEntry) {
  return entry.is_dir ? entry.can_navigate !== false : entry.can_read !== false
}

function requestElevatedOpen(entry: FileEntry) {
  if (!canRequestElevation.value) return
  const directory = currentPath.value
  emit('requestElevation', {
    reason: `You need additional access to open “${entry.name}”.`,
    afterElevating: () => {
      if (explorerDisposed || !isActive.value || !props.paneVisible || currentPath.value !== directory) return
      if (entry.is_dir) navigateTo(entry.path)
      else void openFile(entry.path, true)
    },
  })
}

async function openEntry(entry: FileEntry, input: 'mouse' | 'touch' = 'mouse') {
  if (input === 'touch') {
    if (Date.now() < ignoreTouchNavigationUntil) return
    ignoreTouchNavigationUntil = Date.now() + 600
  }
  if (!canOpenEntry(entry)) { requestElevatedOpen(entry); return }
  if (entry.is_dir) {
    navigateTo(entry.path)
    return
  }
  await openFile(entry.path, true)
}

async function openFile(path: string, addHistory: boolean, request = ++hashFileRequest) {
	const detected = await detectPreview(path)
	if (explorerDisposed || request !== hashFileRequest) return
	if (addHistory) writePathHash(currentPath.value, false, path)
	if (detected.kind !== 'text') {
		editorVisible.value = false
		showDetectedPreview(path, detected)
		return
	}
  showTextEditor(path)
}

function showTextEditor(path: string) {
  previewVisible.value = false
  editorPath.value = path
  editorIsNew.value = false
  editorVisible.value = true
}

async function restoreHashFile(path: string, request = ++hashFileRequest) {
  await openFile(path, false, request)
}

async function navigatePreview(path: string) {
	if (await navigateDetectedPreview(path)) writePathHash(currentPath.value, true, path)
}

function returnPreviewToFolder() {
  if (!previewVisible.value) return
  hashFileRequest++
  hidePreview()
  if (readHashFile() && !goBackToFileFolder(currentPath.value)) writePathHash(currentPath.value, true)
}

function handleSelect(entry: FileEntry, event: MouseEvent) {
  const index = event.shiftKey ? displayedPositions.value.get(entry.path) ?? -1 : -1
  const anchorIndex = event.shiftKey ? displayedPositions.value.get(anchorPath.value) ?? -1 : -1

  if (event.shiftKey && anchorIndex >= 0 && index >= 0) {
    const [start, end] = anchorIndex <= index ? [anchorIndex, index] : [index, anchorIndex]
    const range = filteredEntries.value.slice(start, end + 1).map(item => item.path)
    const next = event.ctrlKey || event.metaKey ? new Set(selectedPaths.value) : new Set<string>()
    for (const path of range) next.add(path)
    selectedPaths.value = next
  } else {
    toggleSelection(entry.path)
    anchorPath.value = entry.path
  }
  fileViewHost.value?.focus({ preventScroll: true })
}

function handleFocus(entry: FileEntry, event: MouseEvent) {
  const previousFocus = focusedPath.value
  focusedPath.value = entry.path
  if (detailsVisible.value) detailsPath.value = entry.path
  const index = event.shiftKey ? displayedPositions.value.get(entry.path) ?? -1 : -1
  const anchor = anchorPath.value || previousFocus || entry.path
  const anchorIndex = event.shiftKey ? displayedPositions.value.get(anchor) ?? -1 : -1

  if (event.shiftKey && anchorIndex >= 0 && index >= 0) {
    const [start, end] = anchorIndex <= index ? [anchorIndex, index] : [index, anchorIndex]
    const range = filteredEntries.value.slice(start, end + 1).map(item => item.path)
    const next = event.ctrlKey || event.metaKey ? new Set(selectedPaths.value) : new Set<string>()
    for (const path of range) next.add(path)
    selectedPaths.value = next
    if (!anchorPath.value) anchorPath.value = anchor
  } else if (event.ctrlKey || event.metaKey) {
    toggleSelection(entry.path)
    anchorPath.value = entry.path
  } else {
    selectedPaths.value = new Set([entry.path])
    anchorPath.value = entry.path
  }
  fileViewHost.value?.focus({ preventScroll: true })
}

function openContext(entry: FileEntry, event: MouseEvent | PointerEvent) {
  const isTouch = 'pointerType' in event && (event.pointerType === 'touch' || event.pointerType === 'pen')
  if (!isTouch) {
    focusedPath.value = entry.path
    anchorPath.value = entry.path
  }
  if (!isTouch && detailsVisible.value) detailsPath.value = entry.path
  contextEntry.value = entry
  contextMenu.value?.show(event)
}

function openBackgroundContext(event: MouseEvent) {
  const target = event.target
  if (!(target instanceof Element) || target.closest('[data-file-entry], button, input, textarea, select, a')) return
  if (!fileClipboard.value) return
  event.preventDefault()
  activatePane()
  clearSelection()
  clearFocus()
  contextEntry.value = null
  contextMenu.value?.show(event)
}

function showActionsMenu(event: Event) {
  contextEntry.value = null
  actionsMenu.value?.toggle(event)
}

function onContextMenuHide() {
  contextEntry.value = null
}

function clearSelection() {
  currentFolderSelected.value = false
  clearSelectionState()
}

function onFileViewClick(event: MouseEvent) {
  const target = event.target
  if (!(target instanceof Element)) return
  if (target.closest('[data-file-entry], button, input, textarea, select, a')) return
  if (!target.closest('[data-file-viewport], [data-empty-list]')) return
  selectCurrentFolder()
}

function selectCurrentFolder() {
  clearSelection()
  clearFocus()
  currentFolderSelected.value = workspace.split.value && !viewingSearch.value && currentPath.value !== '/'
  fileViewHost.value?.focus({ preventScroll: true })
}

function onFileViewPointerDown(event: PointerEvent) {
  if (event.target instanceof Element && event.target.closest('[data-file-entry]')) currentFolderSelected.value = false
}

function clearFocus(fallbackPath = currentPath.value) {
  focusedPath.value = ''
  if (detailsVisible.value) detailsPath.value = fallbackPath
}

function selectAll() {
  replaceSelection(filteredEntries.value.map(entry => entry.path))
  if (filteredEntries.value.length) {
    anchorPath.value = filteredEntries.value[0].path
  }
}

function openRename(entry: FileEntry | null = selectedOne.value) {
  if (!entry || currentPath.value === '/') return
  renameTarget.value = entry
  nameDialogMode.value = 'rename'
  nameDialogVisible.value = true
}

function toggleDetails(entry: FileEntry | null = selectedOne.value) {
  if (detailsVisible.value && (!entry || detailsPath.value === entry.path)) {
    detailsVisible.value = false
    return
  }
  if (!entry) return
  detailsPath.value = entry.path
  detailsVisible.value = true
}

function markFolderSizesChanged(path: string) {
  const affected = (folder: string) => folder === path || path.startsWith(`${folder.replace(/\/$/, '')}/`)
  if (detailsVisible.value && affected(detailsPath.value)) detailsChangedPath.value = detailsPath.value
  const listing = viewingSearch.value ? searchResults : entries
  if (listing.value.some(entry => entry.is_dir && entry.size_status === 'ready' && affected(entry.path))) {
    listing.value = listing.value.map(entry => entry.is_dir && entry.size_status === 'ready' && affected(entry.path)
      ? { ...entry, size_stale_reason: 'changed' } : entry)
  }
}

function updateFolderSizeAge() {
  if (!props.paneVisible) return
  const listing = viewingSearch.value ? searchResults : entries
  const now = Date.now()
  let updated: FileEntry[] | undefined
  for (const [index, entry] of listing.value.entries()) {
    if (entry.size_status !== 'ready' || !entry.is_dir) continue
    if (entry.size_expires_at && now >= Date.parse(entry.size_expires_at)) {
      updated ??= [...listing.value]
      updated[index] = { ...entry, size: 0, size_status: undefined, size_stale_reason: undefined, size_incomplete: undefined,
        size_calculated_at: undefined, size_stale_at: undefined, size_expires_at: undefined }
    } else if (!entry.size_stale_reason && entry.size_stale_at && now >= Date.parse(entry.size_stale_at)) {
      updated ??= [...listing.value]
      updated[index] = { ...entry, size_stale_reason: 'age' }
    }
  }
  if (updated) listing.value = updated
}

function applyCachedFolderSize(value: FileDetails) {
  if (detailsChangedPath.value === value.path && !value.size_stale_reason) detailsChangedPath.value = ''
  const update = (entry: FileEntry): FileEntry => entry.path === value.path ? { ...entry, size: value.size,
    size_status: value.size_status, size_incomplete: value.size_incomplete, size_refreshing: value.size_refreshing,
    size_managed: value.size_managed, size_needs_attention: value.size_needs_attention,
    size_calculated_at: value.size_calculated_at, size_stale_reason: value.size_stale_reason, size_stale_at: value.size_stale_at,
    size_expires_at: value.size_expires_at } : entry
  entries.value = entries.value.map(update)
  if (viewingSearch.value) searchResults.value = searchResults.value.map(update)
}

async function updateSearchFolderSize(path: string) {
  try {
    const details = await api.details(path, false)
    if (details.is_dir && details.size_status === 'ready' && viewingSearch.value) {
      applyCachedFolderSize(details)
    }
  } catch {
    // The folder can be moved or removed after the task completes.
  }
}

async function calculateSize(path: string) {
  if (startingFolderSizes.value.has(path)) return
  startingFolderSizes.value.add(path)
  try {
    await beginOperation('calculate_size', [path])
  } finally {
    startingFolderSizes.value.delete(path)
  }
}

function openNewFolder(event: MouseEvent) {
  // Safari can activate a button without focusing it. Let the dialog retain its opener.
  if (event.currentTarget instanceof HTMLElement) event.currentTarget.focus({ preventScroll: true })
  nameDialogMode.value = 'folder'
  nameDialogVisible.value = true
}

async function onNameDialogSubmit(value: string) {
  if (nameBusy.value) return
  const creating = nameDialogMode.value === 'folder'
  const source = creating ? undefined : renameTarget.value?.path
  if (!creating && !source) return
  const folder = source ? source.slice(0, source.lastIndexOf('/')) || '/' : currentPath.value
  const destination = joinPath(folder, value)
  async function submit(scope?: string) {
    nameBusy.value = true
    try {
      if (source) await api.rename(source, destination, scope)
      else await api.mkdir(destination, scope)
      nameDialogVisible.value = false
      if (source && searchRequest.value) {
        clearSelection(); clearFocus()
        await runSearch({ ...searchRequest.value })
        return
      }
      await refresh(false)
      if (creating && currentPath.value === folder) {
        focusedPath.value = destination
        if (detailsVisible.value) detailsPath.value = destination
        await nextTick()
        const index = filteredEntries.value.findIndex(entry => entry.path === destination)
        if (index >= 0) scrollIndexToTopUnlessAlreadyAtTop(index)
      }
    } catch (err) {
      showError(err, creating ? 'Could not create folder' : 'Could not rename item', scope ? undefined : submit)
    } finally {
      nameBusy.value = false
    }
  }
  await submit()
}

function createDocument(name: string) {
  hashFileRequest++
  editorPath.value = joinPath(currentPath.value, name)
  editorIsNew.value = true
  editorVisible.value = true
}

function setEditorVisible(visible: boolean) {
  if (visible) {
    editorVisible.value = true
    return
  }
  if (editorVisible.value && readHashFile()) {
    // The editor already confirmed this close. Unmount before history events
    // arrive so browser navigation does not prompt for the same discard again.
    editorVisible.value = false
    if (workspace.split.value || !goBackToFileFolder(currentPath.value)) writePathHash(currentPath.value, true)
    return
  }
  editorVisible.value = false
}

function canHidePane() {
  if (editorVisible.value && editorDialog.value && !editorDialog.value.confirmDiscard()) return false
  if (editorVisible.value) {
    editorVisible.value = false
    writePathHash(currentPath.value, true)
  }
  return true
}

function onEditorSaved(path: string) {
  editorIsNew.value = false
  const folder = path.slice(0, path.lastIndexOf('/')) || '/'
  if (currentPath.value !== folder) {
    if (viewingSearch.value) clearSearchView()
    clearParentNavigationQueue()
    currentPath.value = folder
  }
  if (readInternalHashFile() !== path) {
    // Close uses Back, so a Save As must leave its containing folder directly
    // behind the new document rather than the previous document's URL.
    if (readHashFile()) writePathHash(folder, true)
    writePathHash(folder, false, path)
  }
  void refresh(false)
}

function openTransfer(mode: TransferMode, items: FileEntry[] = selectedEntries.value) {
  if (items.length === 0 || currentPath.value === '/') return
  transferMode.value = mode
  transferEntries.value = [...items]
  destinationVisible.value = true
}

async function submitTransfer(destination: string) {
  if (transferBusy.value) return
  transferBusy.value = true
  try {
    await beginOperation(transferMode.value, transferEntries.value.map(entry => entry.path), destination, undefined, () => { destinationVisible.value = false })
  } finally {
    transferBusy.value = false
  }
}

async function transferToOtherPane(mode: TransferMode, items: FileEntry[] = selectedEntries.value) {
  if (!workspace.split.value || !otherPath.value || otherPath.value === '/' || currentPath.value === '/' || !items.length) return
  await beginOperation(mode, items.map(entry => entry.path), otherPath.value)
}

function setFileClipboard(mode: TransferMode, items: FileEntry[] = selectedEntries.value) {
  if (items.length === 0 || currentPath.value === '/') return
  fileClipboard.value = { mode, paths: items.map(item => item.path) }
}

async function pasteClipboard() {
  const clipboard = fileClipboard.value
  if (!clipboard || !canPaste.value) return
  await beginOperation(clipboard.mode, clipboard.paths, currentPath.value, undefined, () => {
    if (clipboard.mode === 'move' && fileClipboard.value === clipboard) fileClipboard.value = null
  })
}

const checkingElevatedTasks = ref(false)

async function elevatedWorkImpact() {
  try {
    const { operations, elevatedWorkInProgress } = await api.operations({ reconcile: false, signal: AbortSignal.timeout(5000) })
    const running = elevatedWorkInProgress ?? operations.some(task => task.state !== 'queued' && isActiveOperation(task) && (task.elevated ?? props.elevated))
    return running ? 'running' : 'idle'
  } catch {
    return 'unknown'
  }
}

async function confirmDropElevation() {
  if (checkingElevatedTasks.value) return
  const expiresAt = props.elevationExpiresAt
  const scope = expiresAt ?? elevationScope.value ?? 'none'
  const canDrop = () => !props.sessionExpired && (!props.elevated || props.elevationExpiresAt === expiresAt)
  checkingElevatedTasks.value = true
  const impact = await elevatedWorkImpact()
  checkingElevatedTasks.value = false
  if (!canDrop()) return

  function showConfirmation(work: Awaited<ReturnType<typeof elevatedWorkImpact>>) {
    const idle = work === 'idle'
    const message = {
      idle: 'Return to your normal permissions?',
      running: 'Removing elevated access will stop the elevated tasks that are still in progress.',
      unknown: 'Could not check for running elevated tasks. Removing access will stop any that are still in progress.',
    }[work]
    confirm.require({
      header: 'Remove elevated access?',
      message,
      icon: 'pi pi-shield',
      rejectLabel: 'Cancel',
      acceptLabel: 'Remove elevation',
      acknowledgement: idle ? undefined : 'I understand that removing access will stop any running elevated tasks.',
      accept: async () => {
        if (!canDrop()) return
        if (idle) {
          const latest = await elevatedWorkImpact()
          if (!canDrop()) return
          if (latest !== 'idle') { showConfirmation(latest); return false }
        }
        try {
          await api.dropElevation(idle, scope)
          emit('refreshSession')
          void loadOperations()
        } catch (err) {
          if (err instanceof ApiError && err.code === 'elevation_changed') emit('refreshSession')
          if (idle && canDrop() && err instanceof ApiError) {
            if (err.code === 'elevated_work_running') { showConfirmation('running'); return false }
            if (err.code === 'elevated_work_unconfirmed') { showConfirmation('unknown'); return false }
          }
          showError(err, 'Could not drop elevated access')
        }
      },
    })
  }
  showConfirmation(impact)
}

function deleteEntries(items: FileEntry[] = selectedEntries.value) {
  if (items.length === 0 || currentPath.value === '/') return
  const description = items.length === 1 ? `“${items[0].name}”` : `${items.length} items`
  confirm.require({
    header: 'Delete',
    message: `Permanently delete ${description}? This cannot be undone.`,
    icon: 'pi pi-exclamation-triangle',
    rejectLabel: 'Cancel',
    acceptLabel: 'Delete permanently',
    acceptProps: { severity: 'danger' },
    accept: () => beginOperation('delete', items.map(item => item.path), undefined, undefined, clearSelection),
  })
}

async function beginOperation(kind: FileOperationRequest['kind'], sources: string[], destination?: string, options?: CompressionOptions, onStarted?: () => void) {
  const { copy_chunk_mib, skip_missing_sources } = userPreferences.value
  const operationOptions = kind === 'copy' || kind === 'move' ? { copy_chunk_mib, skip_missing_sources }
    : options ? { compression: { ...options } } : undefined
  const request: FileOperationRequest = { kind, sources: [...sources], destination, ...operationOptions }
  async function submit(scope?: string) {
    try {
      if (scope) await retryElevated(request, scope)
      else watchTaskPermissions([await startFileOperation(kind, request.sources, destination, operationOptions)], options?.password ? request : undefined)
      if (kind !== 'calculate_size') workspace.signalTaskAdded()
      onStarted?.()
      return true
    } catch (err) {
      return showError(err, kind === 'calculate_size' ? 'Could not start folder size calculation' : `Could not start ${kind}`, scope ? undefined : submit)
    }
  }
  return submit()
}

function watchTaskPermissions(started: FileOperation[], fallback?: FileOperationRequest) {
  if (!canRequestElevation.value) return
  const batch: TaskElevationBatch = { prompted: false, waiting: [], fallback }
  for (const operation of started) {
    // A fast failure can arrive over the socket before the start response.
    const current = operations.value.find(task => task.id === operation.id) ?? operation
    if (isActiveOperation(current)) pendingElevationTasks.set(current.id, batch)
    else offerTaskElevation(current, batch)
  }
}

function offerTaskElevation(operation: FileOperation, batch: TaskElevationBatch) {
  const recipe = operation.elevation_retry ?? batch.fallback
  const retry = recipe && { request: recipe, failedTaskId: operation.id }
  const continueBatch = retry ? (scope: string) => {
    batch.scope = scope
    for (const waiting of batch.waiting.splice(0)) void retryPermissionTask(waiting, scope)
  } : undefined
  const request = taskElevationRequest(operation, continueBatch)
  if (!request || (!batch.scope && !canRequestElevation.value)) return
  if (retry && batch.scope) {
    void retryPermissionTask(retry, batch.scope)
    return
  }
  if (retry) batch.waiting.push(retry)
  if (batch.prompted) return
  batch.prompted = true
  emit('requestElevation', request)
}

async function retryPermissionTask({ request, failedTaskId }: TaskRetry, scope: string) {
  try {
    await retryElevated(request, scope, failedTaskId)
    if (request.kind !== 'calculate_size') workspace.signalTaskAdded()
  } catch (err) {
    showError(err, `Could not retry ${request.kind.replaceAll('_', ' ')}`)
  }
}

async function download(item: FileEntry) {
  if (item.is_dir) {
    await beginOperation('archive', [item.path])
    return
  }
  downloadURL(api.downloadUrl(item.path), item.name)
}

function downloadAllSelected() {
  for (const file of downloadSelection.value) void download(file)
}

function openCompression(items: FileEntry[]) {
  const name = items.length === 1 && !isArchiveName(items[0].name) ? items[0].name : 'Archive'
  compression.value = { name, directory: currentPath.value, sources: items.map(item => item.path) }
}

async function compressSelection(filename: string, options: CompressionOptions) {
  const selection = compression.value
  if (!selection || compressionBusy.value) return
  const destination = joinPath(selection.directory, filename)
  compressionBusy.value = true
  try {
    await beginOperation('compress', selection.sources, destination, options, () => { compression.value = null })
  } finally {
    compressionBusy.value = false
  }
}

async function prepareExtraction(destination: string | null) {
  if (extractBusy.value || extractTargets.value.length === 0) return
  extractBusy.value = true
  try {
    await queueExtractions(extractTargets.value, destination, 'separate_directories', () => { extractVisible.value = false })
  } finally {
    extractBusy.value = false
  }
}

function openExtract(entries: FileEntry[]) {
  extractTargets.value = uniqueArchives(entries)
  extractVisible.value = true
}

async function extractHere(entries: FileEntry[]) {
  await queueExtractions(entries, viewingSearch.value ? null : currentPath.value, 'here')
}

async function queueExtractions(entries: FileEntry[], destination: string | null, layout: 'separate_directories' | 'here', onStarted?: () => void) {
  const sources = uniqueArchives(entries).map(entry => entry.path)
  const { extract_existing_files, extract_delete_archive } = userPreferences.value
  async function submit(scope?: string) {
    try {
      const started = await startExtractions(sources, destination, layout, extract_existing_files, extract_delete_archive, scope)
      if (!scope) watchTaskPermissions(started)
      workspace.signalTaskAdded()
      clearSelection()
      onStarted?.()
    } catch (err) {
      showError(err, 'Could not start extraction', scope ? undefined : submit)
    }
  }
  await submit()
}

function uniqueArchives(entries: FileEntry[]): FileEntry[] {
  const seen = new Set<string>()
  return entries.flatMap(entry => {
    const path = firstArchiveVolume(entry.path)
    if (seen.has(path)) return []
    seen.add(path)
    return [{ ...entry, path, name: path.split('/').pop() ?? entry.name }]
  })
}

function chooseUpload() {
  uploadInput.value?.click()
}

async function uploadFiles(event: Event) {
  const input = event.target as HTMLInputElement
  const files = [...(input.files ?? [])]
  input.value = ''
  await uploadFileList(files, currentPath.value)
}

async function uploadFileList(files: File[], destination: string, scope?: string) {
  const waiting = new Set<File>()
  let prompted = false
  let retryScope: string | undefined
  function uploadError(err: unknown, file: File) {
    const summary = `Could not upload ${file.name}`
    if (!scope && isFilesystemPermissionError(err)) {
      if (retryScope) {
        void uploadFileList([file], destination, retryScope)
        return
      }
      if (canRequestElevation.value) {
        waiting.add(file)
        if (!prompted) {
          prompted = showError(err, summary, elevatedScope => {
            retryScope = elevatedScope
            const retry = [...waiting]
            waiting.clear()
            void uploadFileList(retry, destination, elevatedScope)
          })
          return
        }
      }
    }
    showError(err, summary)
  }
  uploadBatchFolders.set(destination, (uploadBatchFolders.get(destination) ?? 0) + 1)
  try {
    const queued: Array<{ file: File; prepared: PreparedUpload }> = []
    for (const file of files) {
      try {
        const prepared = await api.queueUpload(destination, file, scope)
        queued.push({ file, prepared })
        updateOperation(prepared.operation)
        workspace.signalTaskAdded()
      } catch (err) {
        await loadOperations()
        uploadError(err, file)
      }
    }
    await Promise.all(queued.map(({ file, prepared }) => workspace.enqueueUpload(async () => {
      const current = operations.value.find(operation => operation.id === prepared.operation.id)
      if (current && (['cancelled', 'cancelling', 'failed', 'interrupted'].includes(current.state) || current.attempt_id && current.attempt_id !== prepared.operation.attempt_id)) {
        api.forgetPreparedUpload(prepared.attempt)
        return
      }
      try {
        updateOperation(await api.upload(destination, file, updateOperation, prepared))
      } catch (err) {
        await loadOperations()
        const latest = operations.value.find(operation => operation.id === prepared.operation.id)
        if (latest && ['cancelled', 'cancelling'].includes(latest.state)) return
        // The task update and the upload response can report the same failure in either order.
        const attempt = prepared.operation.attempt_id ?? prepared.attempt
        if (workspace.claimUploadFailureNotice(attempt, messageOf(err)) || isFilesystemPermissionError(err)) uploadError(err, file)
      }
    })))
  } finally {
    const remaining = (uploadBatchFolders.get(destination) ?? 1) - 1
    if (remaining > 0) uploadBatchFolders.set(destination, remaining)
    else {
      uploadBatchFolders.delete(destination)
      if (destination === currentPath.value) scheduleTerminalRefresh()
    }
  }
}

function dropFilesOnFolder(folder: FileEntry, event: DragEvent) {
  if (!canMutate.value) return
  draggingOver.value = false
  if (workspace.drag.value) { void dropInternal(event, folder.path); return }
  const files = [...(event.dataTransfer?.files ?? [])]
  if (files.length) void uploadFileList(files, folder.path)
}

function onViewDragOver(event: DragEvent) {
  if (!canMutate.value) return
  const folder = (event.target as Element).closest<HTMLElement>('[data-drop-directory]')?.dataset.dropDirectory
  dragDestination.value = folder || currentPath.value
  if (workspace.drag.value && event.dataTransfer?.types.includes(fileDragType)) {
    dragAction.value = dropMode(event)
    const allowed = validDragDestination(dragDestination.value, dragAction.value)
    draggingOver.value = allowed
    event.preventDefault()
    event.dataTransfer.dropEffect = allowed ? dragAction.value : 'none'
    return
  }
  const hasFiles = [...(event.dataTransfer?.types ?? [])].includes('Files')
  draggingOver.value = hasFiles
  if (!hasFiles) return
  event.preventDefault()
  if (event.dataTransfer) event.dataTransfer.dropEffect = 'copy'
}

function onViewDragLeave(event: DragEvent) {
  const host = fileViewHost.value
  if (!host) return
  const next = event.relatedTarget as Node | null
  if (!next || !host.contains(next)) {
    draggingOver.value = false
    dragDestination.value = ''
    return
  }
  const element = next instanceof Element ? next : next.parentElement
  dragDestination.value = element?.closest<HTMLElement>('[data-drop-directory]')?.dataset.dropDirectory || currentPath.value
  if (workspace.drag.value) draggingOver.value = validDragDestination(dragDestination.value, dragAction.value)
}

function onBackgroundDrop(event: DragEvent) {
  draggingOver.value = false
  if (!canMutate.value) return
  if (workspace.drag.value) { void dropInternal(event, currentPath.value); return }
  const files = [...(event.dataTransfer?.files ?? [])]
  if (files.length) {
    event.preventDefault()
    void uploadFileList(files, currentPath.value)
  }
}

function startEntryDrag(entry: FileEntry, event: DragEvent) {
  if (currentPath.value === '/' || !event.dataTransfer) { event.preventDefault(); return }
  const items = selectedPaths.value.has(entry.path) ? selectedEntries.value : [entry]
  if (!selectedPaths.value.has(entry.path)) replaceSelection([entry.path])
  workspace.drag.value = { token: crypto.randomUUID(), entries: [...items] }
  event.dataTransfer.setData(fileDragType, workspace.drag.value.token)
  event.dataTransfer.effectAllowed = 'copyMove'
}

function endEntryDrag() { workspace.drag.value = null; draggingOver.value = false }

function validDragDestination(destination: string, mode: TransferMode) {
  return !!workspace.drag.value?.entries.length && workspace.drag.value.entries.every(entry =>
    destination !== entry.path && !(entry.is_dir && destination.startsWith(`${entry.path}/`)) &&
    !(mode === 'move' && destination === (entry.path.slice(0, entry.path.lastIndexOf('/')) || '/')))
}

async function dropInternal(event: DragEvent, destination: string) {
  event.preventDefault()
  event.stopPropagation()
  draggingOver.value = false
  const drag = workspace.drag.value
  const mode = dropMode(event)
  if (!drag || event.dataTransfer?.getData(fileDragType) !== drag.token || !validDragDestination(destination, mode)) return
  const paths = drag.entries.map(entry => entry.path)
  workspace.drag.value = null
  await beginOperation(mode, paths, destination)
}

function goUp(input: 'mouse' | 'touch' = 'mouse') {
  if (input === 'touch') {
    if (Date.now() < ignoreTouchNavigationUntil) return
    ignoreTouchNavigationUntil = Date.now() + 600
  }
  if (!parentPath.value) return
  queuedParentNavigations++
  runQueuedParentNavigation()
}

function finishParentHistoryNavigation() {
  if (!parentHistoryNavigationPending) return
  parentHistoryNavigationPending = false
  runQueuedParentNavigation()
}

function clearParentNavigationQueue() {
  parentHistoryNavigationPending = false
  queuedParentNavigations = 0
}

function runQueuedParentNavigation() {
  if (parentHistoryNavigationPending || queuedParentNavigations === 0) return
  let target = currentPath.value
  const requestedLevels = queuedParentNavigations
  queuedParentNavigations = 0
  for (let level = 0; level < requestedLevels; level++) {
    const parent = parentPathFor(target)
    if (!parent) break
    target = parent
  }
  if (target === currentPath.value) return
  parentHistoryNavigationPending = navigateHistoryAware(target)
}

function openFilter() {
  filterVisible.value = true
  void nextTick(() => filterInput.value?.$el?.focus())
}

function closeFilter() {
  search.value = ''
  filterVisible.value = false
  fileViewHost.value?.focus({ preventScroll: true })
}

function toggleFilter() {
  if (filterVisible.value) closeFilter()
  else openFilter()
}

function toggleDetailsPanel(event?: MouseEvent) {
  if (detailsVisible.value) {
    detailsVisible.value = false
    return
  }
  if (detailsOverlay.value && event?.currentTarget instanceof HTMLElement) event.currentTarget.focus({ preventScroll: true })
  const focused = filteredEntries.value.find(entry => entry.path === focusedPath.value) ?? null
  detailsPath.value = focused?.path ?? currentPath.value
  detailsVisible.value = true
}

function toggleTasks(event: MouseEvent) {
  if (!operationsVisible.value && event.currentTarget instanceof HTMLElement) event.currentTarget.focus({ preventScroll: true })
  operationsVisible.value = !operationsVisible.value
}

function handleDetailsShortcut(event: KeyboardEvent): boolean {
  if (!event.altKey || event.ctrlKey || event.metaKey || event.shiftKey || event.key !== 'Enter') return false
  const target = event.target
  if (target instanceof HTMLInputElement || target instanceof HTMLTextAreaElement || target instanceof HTMLSelectElement || target instanceof HTMLElement && target.isContentEditable) return false
  if (editorVisible.value || previewVisible.value || newDocumentVisible.value || nameDialogVisible.value || compression.value || extractVisible.value || destinationVisible.value) return false
  event.preventDefault()
  toggleDetailsPanel()
  return true
}

function onGlobalKeyDown(event: KeyboardEvent) {
  if (event.defaultPrevented || marquee.preview.value || !isActive.value || !props.paneVisible || props.sessionExpired || hasOpenModal()) return
  if (handleDetailsShortcut(event)) return
  if ((!event.ctrlKey && !event.metaKey) || event.altKey) return
  const key = event.key.toLowerCase()
  if (key === 'v' && canPaste.value) {
    // Navigation can leave focus on a breadcrumb or on the document when a row disappears.
    const target = event.target
    if (!(target instanceof HTMLElement) || target.isContentEditable || target.closest('input, textarea, select, [role="textbox"], [role="combobox"], [role="menu"], [role="dialog"], [role="alertdialog"]')) return
    if (target !== document.body && target !== document.documentElement && !target.closest('[data-pane], #webfile-workspace-toolbar')) return
    event.preventDefault()
    void pasteClipboard()
  }
  if (key === 'f') {
    if (event.shiftKey) {
      if (currentPath.value === '/' || document.querySelector('[role="dialog"], [role="alertdialog"]')) return
      event.preventDefault()
      recursiveSearchVisible.value = true
      return
    }
    event.preventDefault()
    openFilter()
  }
}

function selectTheme(mode: ThemeMode) {
  setTheme(mode)
  userPreferences.value.theme = mode
  themeMenu.value?.hide()
  void savePreferences()
}

function showThemeMenu(event: Event) {
  themeMenu.value?.toggle(event)
}

function onKeyDown(event: KeyboardEvent) {
  if (!isActive.value || hasOpenModal()) return
  if (marquee.preview.value) {
    if (event.key !== 'Tab') event.preventDefault()
    return
  }
  if (handleDetailsShortcut(event)) {
    event.stopPropagation()
    return
  }
  if (event.target instanceof HTMLButtonElement || event.target instanceof HTMLInputElement) return
  if ((event.ctrlKey || event.metaKey) && !event.altKey) {
    const key = event.key.toLowerCase()
    if ((key === 'c' || key === 'x') && selectedEntries.value.length) {
      event.preventDefault()
      setFileClipboard(key === 'c' ? 'copy' : 'move')
      return
    }
  }
  if (event.key.toLowerCase() === 'a' && (event.ctrlKey || event.metaKey)) {
    event.preventDefault()
    selectAll()
    return
  }
  if (event.key === 'Escape') {
    clearSelection()
    return
  }
  if (event.key === 'Delete' || event.key === 'Backspace' && event.metaKey) {
    if (selectedEntries.value.length) {
      event.preventDefault()
      deleteEntries()
    }
    return
  }
  if (event.key === 'F2') {
    event.preventDefault()
    openRename()
    return
  }
  if (event.key === 'Enter') {
    const focused = filteredEntries.value.find(entry => entry.path === focusedPath.value)
    if (focused) {
      event.preventDefault()
      openEntry(focused)
    }
    return
  }
  const arrows = ['ArrowUp', 'ArrowDown', 'ArrowLeft', 'ArrowRight']
  if (!arrows.includes(event.key) || filteredEntries.value.length === 0) return
  event.preventDefault()
  const current = displayedPositions.value.get(focusedPath.value) ?? -1
  const columns = viewMode.value === 'grid' ? Math.max(1, gridColumns.value) : 1
  let next = current < 0 ? 0 : current
  if (current >= 0) {
    if (event.key === 'ArrowUp') next -= columns
    else if (event.key === 'ArrowDown') next += columns
    else if (event.key === 'ArrowLeft') next -= 1
    else if (event.key === 'ArrowRight') next += 1
  }
  next = Math.max(0, Math.min(filteredEntries.value.length - 1, next))
  const entry = filteredEntries.value[next]
  focusedPath.value = entry.path
  if (detailsVisible.value) detailsPath.value = entry.path

  void nextTick(() => scrollIndexIntoView(next))
}

function rememberDirectoryScroll(path: string) {
  if (!navigationReady || loading.value || viewingSearch.value || loadedDirectoryPath !== path || !props.paneVisible) return
  const view = viewMode.value === 'list' ? listView.value : gridView.value
  const position = view?.captureScrollPosition()
  if (!position) return
  directoryScrollPositions.delete(path)
  directoryScrollPositions.set(path, position)
  if (directoryScrollPositions.size > 128) directoryScrollPositions.delete(directoryScrollPositions.keys().next().value!)
}

function scrollFocusedIntoView() {
  const index = displayedPositions.value.get(focusedPath.value) ?? -1
  if (index >= 0) scrollIndexIntoView(index)
}

function scrollIndexIntoView(index: number) {
  if (viewMode.value === 'list') listView.value?.scrollToIndex(index)
  else gridView.value?.scrollToIndex(index)
}

function scrollIndexToTopUnlessAlreadyAtTop(index: number) {
  if (viewMode.value === 'list') listView.value?.scrollToIndexAtTop(index)
  else gridView.value?.scrollToIndexAtTop(index)
}

function isArchive(entry: FileEntry) {
  if (entry.is_dir) return false
  return isArchiveName(entry.name)
}

function joinPath(base: string, name: string): string {
  return `${base === '/' ? '' : base}/${name}`.replace(/\/+/g, '/') || '/'
}

function messageOf(err: unknown): string {
  return err instanceof Error ? err.message : String(err)
}

function showError(err: unknown, summary = 'Operation failed', retry?: (scope: string) => unknown) {
  toast.add({ severity: 'error', summary, detail: messageOf(err), life: 5000 })
  if (err instanceof ApiError && err.code === 'worker_scope_changed') emit('refreshSession')
  if (retry && isActive.value && canRequestElevation.value && isFilesystemPermissionError(err)) {
    emit('requestElevation', { reason: `${summary}. Elevate to retry with the same selection and settings.`, retry: true,
      afterElevating: scope => { if (!explorerDisposed) void retry(scope) } })
    return true
  }
  return false
}

</script>

<template>
  <section class="webfile-explorer relative flex h-full min-h-0 flex-col bg-zinc-950" :data-pane="paneId" :data-pane-position="panePosition" :data-active="isActive" :data-current-folder-selected="currentFolderSelected && workspace.split.value ? 'true' : undefined" :aria-label="paneLabel" @pointerdown.capture="activatePane" @focusin="activatePane" @dragend="endEntryDrag">
    <Teleport to="#webfile-workspace-toolbar" defer>
    <header v-if="isActive" class="border-b border-zinc-800 bg-zinc-900/90 px-3 py-2 backdrop-blur">
      <div class="flex flex-wrap items-center gap-1">
        <img :src="appPath('favicon.svg')" alt="WebFile" width="32" height="32" class="mr-1 h-6 w-6 shrink-0 sm:mr-2 sm:h-8 sm:w-8" draggable="false" />
        <div class="flex items-center gap-1">
          <Button v-tooltip.bottom="'New folder'" icon="pi pi-folder-plus" size="small" severity="secondary" text :disabled="!canMutate" aria-label="New folder" @click="openNewFolder" />
          <Button v-tooltip.bottom="'New file'" icon="pi pi-file-plus" size="small" severity="secondary" text :disabled="!canMutate" aria-label="New file" @click="newDocumentVisible = true" />
          <Button v-tooltip.bottom="'Upload'" icon="pi pi-upload" size="small" severity="secondary" text :disabled="!canMutate" aria-label="Upload" @click="chooseUpload" />
        </div>
        <span class="webfile-divider mx-1 hidden h-6 w-px sm:block" />
        <div class="flex items-center gap-1">
          <Button v-tooltip.bottom="detailsVisible ? 'Close details' : 'Open details'" icon="pi pi-info-circle" size="small" severity="secondary" text class="webfile-toggle" :class="{ 'webfile-toggle-active': detailsVisible }" :aria-label="detailsVisible ? 'Close details' : 'Open details'" :aria-pressed="detailsVisible" @click="toggleDetailsPanel" />
          <Button v-if="selectedEntries.length || fileClipboard" v-tooltip.bottom="'Actions'" icon="pi pi-ellipsis-v" size="small" severity="secondary" text aria-label="Actions" @click="showActionsMenu" />
        </div>

        <span class="min-w-2 flex-1" />
        <Button v-tooltip.bottom="workspace.split.value ? 'Close split view' : 'Split view'" size="small" severity="secondary" text :aria-label="workspace.split.value ? 'Close split view' : 'Split view'" :aria-pressed="workspace.split.value" @click="workspace.toggleSplit()">
          <template #icon>
            <svg class="p-button-icon h-4 w-4 shrink-0" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="1.75" aria-hidden="true">
              <rect x="3" y="4" width="18" height="16" rx="2" />
              <path d="M12 4v16" />
            </svg>
          </template>
        </Button>
        <div class="flex items-center gap-1">
          <Button
            v-tooltip.bottom="operationsVisible ? 'Close tasks' : 'Open tasks'"
            icon="pi pi-list-check"
            size="small"
            severity="secondary"
            text
            class="webfile-toggle"
            :class="{ 'webfile-toggle-active': operationsVisible, 'webfile-task-attention': taskAttention }"
            :badge="taskBadgeCount ? String(taskBadgeCount) : undefined"
            :aria-label="operationsVisible ? 'Close tasks' : 'Open tasks'"
            :aria-pressed="operationsVisible"
            @click="toggleTasks"
          />
          <Button v-tooltip.bottom="'Settings'" icon="pi pi-cog" size="small" severity="secondary" text aria-label="Settings" @click="settingsVisible = true" />
        </div>
        <span class="webfile-divider mx-1 hidden h-6 w-px sm:block" />
        <Button v-tooltip.bottom="`Theme: ${themeMode}`" :icon="themeMode === 'system' ? 'pi pi-palette' : themeMode === 'dark' ? 'pi pi-moon' : 'pi pi-sun'" size="small" severity="secondary" text aria-label="Choose theme" @click="showThemeMenu" />
        <Menu ref="themeMenu" popup :model="themeItems">
          <template #item="{ item, props }">
            <a v-bind="props.action" @click="selectTheme(item.mode)">
              <span :class="item.icon" />
              <span class="ml-2">{{ item.label }}</span>
            </a>
          </template>
        </Menu>
        <span v-if="props.username || props.showLogout" class="webfile-divider mx-1 hidden h-6 w-px sm:block" />
        <Button
          v-if="props.elevationAvailable && !props.elevated"
          v-tooltip.bottom="'Elevate access'"
          icon="pi pi-shield"
          severity="secondary"
          text
          rounded
          aria-label="Elevate access"
          @click="emit('requestElevation')"
        />
        <Button
          v-if="props.elevated || elevatedWorkInProgress"
          v-tooltip.bottom="'Drop elevated access'"
          :label="props.elevated ? elevationLabel : 'Stop elevated work'"
          :aria-busy="checkingElevatedTasks"
          icon="pi pi-shield"
          severity="warn"
          size="small"
          outlined
          aria-label="Drop elevated access"
          @click="confirmDropElevation"
        />
        <span class="hidden items-center gap-1 text-xs text-zinc-500 sm:flex">
          <i class="pi pi-circle-fill text-[0.45rem]" :class="watchConnected ? 'webfile-accent-success' : 'text-zinc-600'" /> live
        </span>
        <span v-if="props.username" class="hidden text-xs text-zinc-400 sm:inline">{{ props.username }}</span>
        <Button v-if="props.showLogout" v-tooltip.bottom="'Sign out'" icon="pi pi-sign-out" severity="secondary" text rounded aria-label="Sign out" @click="emit('logout')" />
        <input ref="uploadInput" class="hidden" type="file" multiple @change="uploadFiles" />
      </div>
    </header>

    </Teleport>

    <SearchDialog v-model:visible="recursiveSearchVisible" :path="currentPath" :show-hidden="showHidden" :initial="searchRequest" @search="startSearch" />
    <div v-if="error" class="webfile-alert-error flex flex-wrap items-center gap-2 border-b px-4 py-3 text-sm">
      <span>{{ error }}</span>
      <Button v-if="directoryAccessDenied && canRequestElevation" label="Elevate access…" icon="pi pi-shield" size="small" severity="secondary"
        @click="emit('requestElevation', { reason: 'You need additional access to open this folder.' })" />
    </div>

    <div class="webfile-pane-navigation flex shrink-0 flex-wrap items-center gap-2 border-b border-zinc-800 bg-zinc-950 px-3 py-2">
      <nav ref="breadcrumbScroll" class="min-w-0 flex-1 basis-full overflow-x-auto" aria-label="Breadcrumb" data-breadcrumb-scroll :data-single-root="singleRootPath ? 'true' : 'false'">
        <div ref="breadcrumbContent" class="flex min-w-max items-center gap-1 text-sm">
          <template v-for="(crumb, index) in breadcrumbs" :key="crumb.path">
            <i v-if="index" class="pi pi-angle-right text-xs text-zinc-600" />
            <button class="rounded px-2 py-1 text-zinc-300 hover:bg-zinc-800" :aria-current="index === breadcrumbs.length - 1 ? 'page' : undefined" @click="navigateBreadcrumb(crumb.path)">
              {{ crumb.name }}
            </button>
          </template>
        </div>
      </nav>
      <div class="webfile-pane-toolbar flex w-full min-w-0 items-center gap-2">
      <div class="flex shrink-0 items-center gap-1 text-xs text-zinc-400" data-selection-toolbar>
        <Button
          v-tooltip.bottom="selectionControlsVisible ? 'Hide selection controls' : 'Show selection controls'"
          icon="pi pi-check-square"
          size="small"
          severity="secondary"
          text
          class="webfile-toggle"
          :class="{ 'webfile-toggle-active': selectionControlsVisible }"
          :aria-label="selectionControlsVisible ? 'Hide selection controls' : 'Show selection controls'"
          :aria-pressed="selectionControlsVisible"
          @click="selectionControlsVisible = !selectionControlsVisible"
        />
        <template v-if="selectionControlsVisible || selectedEntries.length">
          <span class="ml-1 whitespace-nowrap tabular-nums" :aria-label="`${selectedEntries.length} selected`">{{ selectedEntries.length }}<span class="webfile-selection-count-label"> selected</span></span>
          <Button v-tooltip.bottom="'Select all'" class="webfile-pane-secondary" icon="pi pi-list-check" size="small" severity="secondary" text rounded aria-label="Select all" :disabled="filteredEntries.length === 0 || selectedEntries.length === filteredEntries.length" @click="selectAll" />
          <Button v-tooltip.bottom="'Clear selection'" class="webfile-pane-secondary" icon="pi pi-times" size="small" severity="secondary" text rounded aria-label="Clear selection" :disabled="selectedEntries.length === 0" @click="clearSelection" />
        </template>
      </div>
      <div class="ml-auto flex min-w-0 items-center gap-2 overflow-x-auto" data-pane-actions>
      <Button v-tooltip.bottom="'Refresh'" icon="pi pi-refresh" size="small" severity="secondary" text aria-label="Refresh" @click="refreshView" />
      <span class="webfile-pane-secondary h-6 w-px shrink-0 bg-zinc-800" />
      <div class="webfile-pane-secondary flex shrink-0 items-center gap-2">
      <Button v-tooltip.bottom="'Sort files'" icon="pi pi-sort-alt" size="small" severity="secondary" text aria-label="Sort files" @click="sortMenu.toggle($event)" />
      <Menu ref="sortMenu" :model="sortItems" popup />
      <Button v-tooltip.bottom="'Search beneath this folder'" icon="pi pi-search-plus" size="small" severity="secondary" text aria-label="Search beneath this folder" :disabled="currentPath === '/'" @click="recursiveSearchVisible = true" />
      <Button v-tooltip.bottom="filterVisible ? 'Close filter' : 'Filter (Ctrl+F)'" icon="pi pi-search" size="small" severity="secondary" text class="webfile-toggle" :class="{ 'webfile-toggle-active': filterVisible }" :aria-label="filterVisible ? 'Close filter' : 'Open filter'" :aria-pressed="filterVisible" @click="toggleFilter" />
      </div>
      <div class="flex shrink-0 items-center gap-1" data-pane-view-controls>
        <Button v-if="!viewingSearch" v-tooltip.bottom="showHidden ? 'Hide dot files' : 'Show dot files'" icon="pi pi-eye" size="small" severity="secondary" text class="webfile-toggle webfile-pane-secondary" :class="{ 'webfile-toggle-active': showHidden }" :aria-label="showHidden ? 'Hide dot files' : 'Show dot files'" :aria-pressed="showHidden" @click="showHidden = !showHidden" />
        <Button v-tooltip.bottom="'More folder actions'" class="webfile-pane-overflow" icon="pi pi-ellipsis-v" size="small" severity="secondary" text aria-label="More folder actions" @click="paneOverflowMenu.toggle($event)" />
        <Menu ref="paneOverflowMenu" :model="paneOverflowItems" class="max-h-[70vh] overflow-y-auto" popup />
        <span class="inline-flex overflow-hidden rounded-md border border-zinc-700">
          <button v-tooltip.bottom="'List view'" class="px-2.5 py-1.5" :class="viewMode === 'list' ? 'webfile-view-active' : 'text-zinc-400'" aria-label="List view" @click="viewMode = 'list'"><i class="pi pi-list" /></button>
          <SplitButton
            v-tooltip.bottom="'Grid view and tile size'"
            :model="gridSizeItems"
            icon="pi pi-th-large"
            size="small"
            text
            class="webfile-grid-split"
            :class="{ 'webfile-grid-split-active': viewMode === 'grid' }"
            :button-props="{ 'aria-label': 'Grid view', 'aria-pressed': viewMode === 'grid' }"
            :menu-button-props="{ 'aria-label': 'Grid size' }"
            @click="viewMode = 'grid'"
          />
        </span>
      </div>
      </div>
    </div>

      <div v-if="filterVisible" class="w-full">
        <InputText ref="filterInput" v-model="search" size="small" fluid :placeholder="viewingSearch ? 'Filter search results' : 'Filter this folder'" :aria-label="viewingSearch ? 'Filter search results' : 'Filter this folder'" @keydown.escape="closeFilter" />
      </div>
    </div>
    <section v-if="searchRequest" class="shrink-0 border-b border-zinc-800 px-4 py-3" aria-label="Search results">
      <div class="flex flex-wrap items-center justify-between gap-2">
        <div class="min-w-0"><h2 class="break-words text-sm font-semibold"><i class="pi pi-search mr-2" />Search results for “{{ searchRequest.query }}”</h2><p class="mt-1 break-all text-xs text-zinc-500">Beneath {{ searchRequest.path }} · {{ searchRequest.kind === 'all' ? 'Files and folders' : searchRequest.kind }}<span v-if="searchRequest.wildcard"> · Wildcards</span><span v-if="searchRequest.case_sensitive"> · Match case</span><span v-if="searchRequest.show_hidden"> · Including dotfiles</span></p></div>
        <div class="flex flex-wrap gap-2"><Button v-if="searchBusy" label="Cancel search" size="small" severity="secondary" @click="cancelSearch" /><Button label="Refine search" size="small" severity="secondary" @click="recursiveSearchVisible = true" /><Button label="Back to folder" size="small" severity="secondary" @click="exitSearch" /></div>
      </div>
      <p class="mt-2 text-xs text-zinc-400" role="status"><i v-if="searchBusy" class="pi pi-spinner pi-spin mr-2" />{{ searchMessage }} · {{ searchResults.length }} results · {{ searchScanned }} entries checked<span v-if="searchSkipped"> · {{ searchSkipped }} inaccessible or unavailable entries skipped</span></p>
      <p v-if="searchError" class="webfile-text-error mt-2 text-sm" role="alert">{{ searchError }}</p>
    </section>
    <div ref="fileViewLayout" class="flex min-h-0 flex-1">
      <div
        ref="fileViewHost"
        class="relative min-h-0 min-w-0 flex-1 outline-none"
        tabindex="0"
        @keydown="onKeyDown"
        @click="onFileViewClick"
        @contextmenu="openBackgroundContext"
        @pointerdown.capture="onFileViewPointerDown"
        @dragover="onViewDragOver"
        @dragleave="onViewDragLeave"
        @drop="onBackgroundDrop"
      >
        <div v-if="marqueeRectangle" aria-hidden="true" data-selection-marquee
          class="webfile-marquee pointer-events-none absolute z-20 border"
          :style="{ left: `${marqueeRectangle.left}px`, top: `${marqueeRectangle.top}px`, width: `${marqueeRectangle.width}px`, height: `${marqueeRectangle.height}px` }" />
        <div v-if="draggingOver && !folderDropTarget" data-pane-drop-target class="webfile-drop-overlay pointer-events-none absolute inset-3 z-30 grid place-items-center rounded-xl border-2 border-dashed text-sm font-medium">
          {{ dragLabel }}
        </div>

        <div v-if="loading" class="grid h-full place-items-center"><ProgressSpinner class="h-10 w-10" /></div>
        <div v-else-if="(search || viewingSearch) && filteredEntries.length === 0" data-empty-list class="grid h-full place-items-center p-8 text-center text-zinc-500">
          <div><i class="pi pi-search mb-3 text-4xl" /><p>{{ searchBusy ? 'Searching for files…' : 'No matching files' }}</p></div>
        </div>
        <div v-else class="flex h-full min-h-0 flex-col">
          <VirtualFileList
            :sort-field="sortField"
            :sort-direction="sortDirection"
            @sort="chooseSort($event)"
            v-if="viewMode === 'list'"
            ref="listView"
            class="min-h-0 flex-1"
            :entries="filteredEntries"
            :selected-paths="listingSelection"
            :cut-paths="cutPaths"
            :focused-path="focusedPath"
            :selection-controls-visible="selectionControlsVisible"
            :parent-path="viewingSearch ? '' : parentPath"
            :show-location="viewingSearch"
            :compact="workspace.split.value"
            :can-drag="currentPath !== '/'"
            :drop-target-path="folderDropTarget"
            @dragentry="startEntryDrag"
            @select="handleSelect"
            @focus="handleFocus"
            @activate="openEntry"
            @parent="goUp"
            @context="openContext"
            @dropfiles="dropFilesOnFolder"
          />
          <VirtualFileGrid
            v-else
            ref="gridView"
            class="min-h-0 flex-1"
            :entries="filteredEntries"
            :selected-paths="listingSelection"
            :cut-paths="cutPaths"
            :focused-path="focusedPath"
            :selection-controls-visible="selectionControlsVisible"
            :size="gridSize"
            :thumbnail-pending-paths="[...pendingVideoThumbnailPaths]"
            :parent-path="viewingSearch ? '' : parentPath"
            :show-location="viewingSearch"
            :can-drag="currentPath !== '/'"
            :drop-target-path="folderDropTarget"
            @dragentry="startEntryDrag"
            @select="handleSelect"
            @focus="handleFocus"
            @activate="openEntry"
            @parent="goUp"
            @context="openContext"
            @dropfiles="dropFilesOnFolder"
            @columns-change="gridColumns = $event"
          />
        </div>
      </div>
      <DetailsDialog :visible="detailsVisible && paneVisible && (!detailsOverlay || isActive)" :overlay="detailsOverlay"
        :path="detailsPath" :size-revision="detailsSizeRevision" :size-stale-reason="detailsSizeStaleReason"
        @update:visible="detailsVisible = $event" @error="showError($event, 'Could not load details')" @size-ready="applyCachedFolderSize" />
    </div>

    <ContextMenu ref="contextMenu" :model="contextItems" :base-z-index="1100" :pt="{ transition: { css: false } }" @hide="onContextMenuHide" />
    <Menu ref="actionsMenu" popup :model="contextItems" />

    <Dialog :visible="downloadSelection.length > 0" :header="`Download ${downloadSelection.length} files`" modal :style="{ width: 'min(28rem, 96vw)' }" @update:visible="!$event && (downloadSelection = [])">
      <ul class="max-h-[45vh] space-y-1 overflow-y-auto">
        <li v-for="file in downloadSelection" :key="file.path">
          <a :href="api.downloadUrl(file.path)" :download="file.name" class="flex items-center justify-between gap-3 rounded px-3 py-2 text-sm hover:bg-zinc-800">
            <span class="min-w-0 break-all">{{ file.name }}</span>
            <i class="pi pi-download shrink-0" aria-hidden="true" />
          </a>
        </li>
      </ul>
      <template #footer>
        <Button label="Download all" icon="pi pi-download" @click="downloadAllSelected" />
      </template>
    </Dialog>

    <NewDocumentDialog v-model:visible="newDocumentVisible" @create="createDocument" />
    <CompressionDialog
      :visible="compression !== null"
      :busy="compressionBusy"
      :default-format="userPreferences.compress_default_format"
      :initial-name="compression?.name"
      :directory="compression?.directory"
      @update:visible="!$event && (compression = null)"
      @submit="compressSelection"
    />
    <NameDialog
      v-model:visible="nameDialogVisible"
      :busy="nameBusy"
      :title="nameDialogMode === 'folder' ? 'New folder' : 'Rename'"
      :label="nameDialogMode === 'folder' ? 'Folder name' : 'New name'"
      :initial-value="nameDialogMode === 'rename' ? renameTarget?.name : ''"
      :submit-label="nameDialogMode === 'folder' ? 'Create' : 'Rename'"
      @submit="onNameDialogSubmit"
    />
    <SettingsDialog v-if="isPrimary" v-model:visible="settingsVisible" :preferences="currentPreferences()" :saving="settingsSaving" :worker-scope="taskWorkerScope" @save="saveSettings" />
    <EditorDialog v-if="editorVisible && paneVisible" ref="editorDialog" :visible="editorVisible" :active="isActive && paneVisible && !sessionExpired" :path="editorPath" :is-new="editorIsNew" :theme="resolvedTheme" :preferences="userPreferences" @update:visible="setEditorVisible" @saved="onEditorSaved" />
    <FilePreview :visible="previewVisible && paneVisible" :active="isActive" :path="previewPath" :kind="previewKind" :content-type="previewContentType" :folder-path="currentPath" :entries="filteredEntries" @return-to-folder="returnPreviewToFolder" @navigate="navigatePreview" @edit-text="showTextEditor" />
    <ExtractDialog v-model:visible="extractVisible" :archives="extractTargets" :current-folder="currentPath" :busy="extractBusy" :existing-files="userPreferences.extract_existing_files" :show-hidden="showHidden" :hide-inaccessible="userPreferences.hide_inaccessible" :delete-archive="userPreferences.extract_delete_archive" @extract="prepareExtraction" />
    <DestinationDialog
      v-model:visible="destinationVisible"
      :busy="transferBusy"
      :mode="transferMode"
      :count="transferEntries.length"
      :initial-path="currentPath"
      :show-hidden="showHidden"
      :hide-inaccessible="userPreferences.hide_inaccessible"
      @submit="submitTransfer"
    />
  </section>
</template>
