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

const mainHashKeys = { path: 'path', file: 'file' }
const rightHashKeys = { path: 'rightPath', file: 'rightFile' }

function hasRightLocation(params: URLSearchParams) {
  return params.has(rightHashKeys.path) || params.has(rightHashKeys.file)
}

export function useExplorerNavigation(username: string, pane: 'left' | 'right', isSplit: () => boolean, isActive: () => boolean) {
  const suffix = pane === 'right' ? ':right' : ''
  const currentPathStorageKey = `webfile-current-path:${username}${suffix}`
  const explorerStateStorageKey = `webfile-explorer-state:${username}${suffix}`

  function readHashKeys(params: URLSearchParams) {
    if (!isSplit()) {
      if (!isActive()) return null
      return pane === 'right' && hasRightLocation(params) ? rightHashKeys : mainHashKeys
    }
    // Older history entries can describe a single pane even after splitting again.
    if (!hasRightLocation(params) && window.history.state?.webfileSinglePane === 'right') {
      return pane === 'right' ? mainHashKeys : null
    }
    return pane === 'right' ? rightHashKeys : mainHashKeys
  }

  function shouldNormalizeHash() {
    return !isSplit() && hasRightLocation(new URLSearchParams(window.location.hash.slice(1)))
  }

  function singlePaneHash(params: URLSearchParams) {
    if (pane === 'right' && hasRightLocation(params)) {
      for (const field of ['path', 'file'] as const) {
        const value = params.get(rightHashKeys[field])
        if (value) params.set(mainHashKeys[field], value)
        else params.delete(mainHashKeys[field])
      }
    }
    params.delete(rightHashKeys.path)
    params.delete(rightHashKeys.file)
    params.sort()
    return params.toString()
  }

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
    const params = new URLSearchParams(window.location.hash.slice(1))
    const keys = readHashKeys(params)
    const value = keys && params.get(keys.path)
    return value?.startsWith('/') ? value : null
  }

  function readHashFile(): string | null {
    const params = new URLSearchParams(window.location.hash.slice(1))
    const keys = readHashKeys(params)
    if (!keys) return null
    const value = params.get(keys.file)
    if (!value) return null
    if (value.startsWith('/')) return value
    if (value.includes('/')) return null
    const directory = params.get(keys.path)
    if (!directory?.startsWith('/')) return null
    return `${directory.replace(/\/$/, '')}/${value}`
  }

  function writeHash(path: string, replace = false, file: string | null = null, visiblePath = path) {
    const split = isSplit()
    if (!split && !isActive()) return
    const keys = split && pane === 'right' ? rightHashKeys : mainHashKeys
    const fileName = file?.split('/').at(-1) ?? ''
    const params = new URLSearchParams(window.location.hash.slice(1))
    const previousHash = params.toString()
    if (!split) {
      params.delete(rightHashKeys.path)
      params.delete(rightHashKeys.file)
    }
    params.set(keys.path, visiblePath)
    if (fileName) params.set(keys.file, fileName)
    else params.delete(keys.file)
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
    const sharedState = { ...window.history.state, webfilePosition: position, webfileSinglePane: split ? null : pane }
    if (!replace) sharedState.webfilePreviousHash = previousHash
    const nextState = pane === 'right' ? { ...sharedState, webfileRightHistory: state } : { ...sharedState, ...state }
    window.history[replace ? 'replaceState' : 'pushState'](nextState, '', url)
  }

  function goBackToFileFolder(path: string): boolean {
    const params = new URLSearchParams(window.location.hash.slice(1))
    const keys = readHashKeys(params)
    if (!keys || !params.has(keys.file)) return false
    params.delete(keys.file)
    const previousHash = window.history.state?.webfilePreviousHash
    if (typeof previousHash === 'string') {
      // Back is safe only when it restores this folder and leaves the other pane as it is.
      if (isSplit()) {
        if (previousHash !== params.toString()) return false
      } else if (singlePaneHash(new URLSearchParams(previousHash)) !== singlePaneHash(params)) return false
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

  return { readSessionPath, readSessionState, readHashPath, readHashFile, shouldNormalizeHash, writeHash, goToPathInHistory, goBackToFileFolder, storePath, clearPath, storeState }
}
