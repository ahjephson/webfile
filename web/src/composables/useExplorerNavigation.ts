export type ExplorerSessionState = {
  directory: string
  selectedPaths: string[]
  focusedPath: string
  detailsVisible: boolean
  detailsPath: string
}

type FolderHistoryEntry = {
  path: string
  position: number
}

type WebFileHistoryState = {
  webfilePath: string
  webfileFile: string | null
  webfilePosition: number
  webfileFolderTrail: FolderHistoryEntry[]
}

const maxFolderTrailEntries = 128

export function useExplorerNavigation(username: string, pane: 'left' | 'right' = 'left') {
  const suffix = pane === 'right' ? ':right' : ''
  const pathParameter = pane === 'right' ? 'rightPath' : 'path'
  const fileParameter = pane === 'right' ? 'rightFile' : 'file'
  const currentPathStorageKey = `webfile-current-path:${username}${suffix}`
  const explorerStateStorageKey = `webfile-explorer-state:${username}${suffix}`

  function readSessionPath(fallback = '/'): string {
    try {
      const stored = window.sessionStorage.getItem(currentPathStorageKey)
      return stored?.startsWith('/') ? stored : fallback
    } catch {
      return fallback
    }
  }

  function readSessionState(): ExplorerSessionState {
    const fallback: ExplorerSessionState = { directory: '', selectedPaths: [], focusedPath: '', detailsVisible: false, detailsPath: '' }
    try {
      const stored = window.sessionStorage.getItem(explorerStateStorageKey)
      if (!stored) return fallback
      const parsed = JSON.parse(stored) as Partial<ExplorerSessionState>
      return {
        directory: typeof parsed.directory === 'string' ? parsed.directory : '',
        selectedPaths: Array.isArray(parsed.selectedPaths) ? parsed.selectedPaths.filter(path => typeof path === 'string') : [],
        focusedPath: typeof parsed.focusedPath === 'string' ? parsed.focusedPath : '',
        detailsVisible: parsed.detailsVisible === true,
        detailsPath: typeof parsed.detailsPath === 'string' ? parsed.detailsPath : '',
      }
    } catch {
      return fallback
    }
  }

  function readHashPath(): string | null {
    const value = new URLSearchParams(window.location.hash.replace(/^#/, '')).get(pathParameter)
    return value?.startsWith('/') ? value : null
  }

  function readHashFile(): string | null {
    const params = new URLSearchParams(window.location.hash.replace(/^#/, ''))
    const value = params.get(fileParameter)
    if (!value) return null
    if (value.startsWith('/')) return value
    if (value.includes('/')) return null
    const directory = params.get(pathParameter)
    if (!directory?.startsWith('/')) return null
    return `${directory.replace(/\/$/, '')}/${value}`
  }

  function writeHash(path: string, replace = false, file: string | null = null, visiblePath = path) {
    const fileName = file?.split('/').at(-1) ?? ''
    const params = new URLSearchParams(window.location.hash.replace(/^#/, ''))
    const previousHash = params.toString()
    params.set(pathParameter, visiblePath)
    if (fileName) params.set(fileParameter, fileName)
    else params.delete(fileParameter)
    const url = `${window.location.pathname}${window.location.search}#${params}`
    const current = readWebFileHistoryState()
    const previousPosition = Number.isInteger(window.history.state?.webfilePosition) ? window.history.state.webfilePosition : 0
    const position = replace ? previousPosition : previousPosition + 1
    let folderTrail = current?.webfileFolderTrail ? [...current.webfileFolderTrail] : []
    if (!fileName) {
      folderTrail = folderTrail.filter(entry => entry.position !== position)
      folderTrail.push({ path, position })
      folderTrail = folderTrail.slice(-maxFolderTrailEntries)
    }
    const state: WebFileHistoryState = {
      webfilePath: path,
      webfileFile: fileName || null,
      webfilePosition: position,
      webfileFolderTrail: folderTrail,
    }
    const sharedState = { ...window.history.state, webfilePosition: position }
    if (!replace) sharedState.webfilePreviousHash = previousHash
    const nextState = pane === 'right' ? { ...sharedState, webfileRightHistory: state } : { ...sharedState, ...state }
    window.history[replace ? 'replaceState' : 'pushState'](nextState, '', url)
  }

  function goBackToFileFolder(path: string): boolean {
    const params = new URLSearchParams(window.location.hash.slice(1))
    if (!params.has(fileParameter)) return false
    params.delete(fileParameter)
    const previousHash = window.history.state?.webfilePreviousHash
    if (typeof previousHash === 'string') {
      // Back is safe only when it restores this folder and leaves the other pane as it is.
      if (previousHash !== params.toString()) return false
    } else {
      // Older entries only recorded folder positions for each pane.
      const current = readWebFileHistoryState()
      if (!current || pane !== 'left' || params.has('rightPath') || params.has('rightFile') ||
        !current.webfileFolderTrail.some(entry => entry.path === path && entry.position === current.webfilePosition - 1)) return false
    }
    window.history.back()
    return true
  }

  function goToPathInHistory(path: string): boolean {
    const current = readWebFileHistoryState()
    if (!current) return false
    const target = current.webfileFolderTrail
      .filter(entry => entry.path === path && entry.position < current.webfilePosition)
      .at(-1)
    if (!target) return false
    window.history.go(target.position - current.webfilePosition)
    return true
  }

  function readWebFileHistoryState(): WebFileHistoryState | null {
    const shared = window.history.state
    const value = (pane === 'right' ? shared?.webfileRightHistory : shared) as Partial<WebFileHistoryState> | null
    const position = shared?.webfilePosition
    if (!value || typeof position !== 'number' || !Number.isInteger(position) || !Array.isArray(value.webfileFolderTrail)) return null
    const folderTrail = value.webfileFolderTrail.filter((entry): entry is FolderHistoryEntry => (
      typeof entry?.path === 'string' && entry.path.startsWith('/') && Number.isInteger(entry.position)
    ))
    return {
      webfilePath: typeof value.webfilePath === 'string' ? value.webfilePath : '',
      webfileFile: typeof value.webfileFile === 'string' ? value.webfileFile : null,
      webfilePosition: position,
      webfileFolderTrail: folderTrail,
    }
  }

  function storePath(path: string) {
    try {
      window.sessionStorage.setItem(currentPathStorageKey, path)
    } catch {
      return
    }
  }

  function clearPath() {
    try {
      window.sessionStorage.removeItem(currentPathStorageKey)
    } catch {
      return
    }
  }

  function storeState(state: ExplorerSessionState) {
    try {
      window.sessionStorage.setItem(explorerStateStorageKey, JSON.stringify(state))
    } catch {
      return
    }
  }

  return { readSessionPath, readSessionState, readHashPath, readHashFile, writeHash, goToPathInHistory, goBackToFileFolder, storePath, clearPath, storeState }
}
