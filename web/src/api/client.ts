import type {
  DirectoryResponse,
  DirectoryFolderSize,
  DocumentPreviewData,
  FileContent,
  FileDetails,
  FileEntry,
  FileOperation,
  FileOperationRequest,
  OperationOptions,
  Preferences,
  UploadSession,
  VideoThumbnailJob,
  ThumbnailFailure,
  ThumbnailFailureCursor,
  JobHistoryRef,
  MaintenanceSuspension,
  ManagedSizeScheduledCheck,
  ManagedSizeSettings,
  ManagedSizeStatus,
  SearchRequest,
  SearchUpdate,
  ConflictDecision,
} from '@/types/files'
import { appPath } from '@/base'

export class ApiError extends Error {
  constructor(
    message: string,
    public readonly status: number,
    public readonly code?: string,
  ) {
    super(message)
  }
}

let csrfToken = ''

function setCSRF(value?: string) {
  csrfToken = value ?? ''
}

async function request<T>(url: string, init?: RequestInit): Promise<T> {
  const headers = new Headers(init?.headers)
  const method = (init?.method ?? 'GET').toUpperCase()
  if (csrfToken && ['POST', 'PUT', 'PATCH', 'DELETE'].includes(method)) {
    headers.set('X-WebFile-CSRF', csrfToken)
  }
  const response = await fetch(appPath(url), { ...init, headers })
  if (response.type === 'opaqueredirect') {
    throw new ApiError('Sign in through your authentication proxy.', 401, 'authentication_redirect')
  }
  if (!response.ok) {
    let message = `${response.status} ${response.statusText}`
    let code: string | undefined
    try {
      const body = await response.json() as { error?: string; code?: string }
      message = body.error ?? message
      code = body.code
    } catch {
      // Keep the HTTP status message.
    }
    throw new ApiError(message, response.status, code)
  }
  if (response.status === 204) {
    return undefined as T
  }
  return response.json() as Promise<T>
}

function withPath(endpoint: string, path: string): string {
  const query = new URLSearchParams({ path })
  return `${endpoint}?${query}`
}

function operationHeaders(workerScope?: string) {
  const headers = new Headers({ 'Content-Type': 'application/json' })
  if (workerScope) headers.set('X-WebFile-Worker-Scope', workerScope)
  return headers
}

function arrayOrEmpty<T>(value: T[] | null | undefined): T[] {
  return Array.isArray(value) ? value : []
}

export interface SessionUser {
  username: string
  uid: number
  gid: number
  home: string
}

export interface SessionStatus {
  authenticated: boolean
  mode: 'none' | 'pam' | 'proxy'
  user?: SessionUser
  csrf_token?: string
  elevation_available?: boolean
  elevated?: boolean
  elevation_expires_at?: string
  logout_url?: string
}

export interface HealthStatus {
  ok: boolean
  version: string
  commit: string
  build_date: string
}

export interface FolderSizeDiagnostics {
  backend: 'memory' | 'sqlite'
  sqlite_lookup?: 'preload' | 'direct'
  entries: number
  max_entries: number
  stale_entries: number
  restored_entries: number
  estimated_memory_bytes: number
  fresh_for: string
  retain_for: string
  pending_scans: number
  sqlite_disk_bytes: number | null
}

export interface ArchivePreviewEntry {
  path: string
  is_dir: boolean
  size: number
  modified?: string
  encrypted: boolean
}

interface UploadInitResponse {
  upload: UploadSession
  operation: FileOperation
}

export interface PreparedUpload extends UploadInitResponse {
  attempt: string
}

interface UploadChunkResponse extends UploadInitResponse {
  complete: boolean
}

const uploadFailureMessage = 'The transfer was interrupted. Please try again to resume it.'
const uploadChunkSize = 8 * 1024 * 1024

async function uploadPrefixDigest(file: File, offset: number): Promise<string> {
  if (!crypto.subtle) throw new Error('Resuming an upload requires HTTPS or localhost.')
  const blockDigests = new Uint8Array(Math.ceil(offset / uploadChunkSize) * 32)
  for (let start = 0, index = 0; start < offset; start += uploadChunkSize, index += 32) {
    const block = await file.slice(start, Math.min(start + uploadChunkSize, offset)).arrayBuffer()
    blockDigests.set(new Uint8Array(await crypto.subtle.digest('SHA-256', block)), index)
  }
  const digest = await crypto.subtle.digest('SHA-256', blockDigests)
  return Array.from(new Uint8Array(digest), byte => byte.toString(16).padStart(2, '0')).join('')
}
const failureStorageKey = appPath('pending-upload-failures-v1')
const queuedStorageKey = appPath('prepared-uploads-v1')
type PendingUploadFailure = { id: string; attempt_id: string }
const pendingUploadFailures = new Map<string, PendingUploadFailure>()
const preparedUploads = new Map<string, PendingUploadFailure>()
const reportingUploadFailures = new Map<string, Promise<FileOperation | undefined>>()
const failureKey = (failure: PendingUploadFailure) => failure.attempt_id
try {
  for (const storageKey of [failureStorageKey, queuedStorageKey]) {
    const saved: unknown = JSON.parse(sessionStorage.getItem(storageKey) ?? '[]')
    if (Array.isArray(saved)) for (const item of saved) {
      if (item && typeof item.id === 'string' && typeof item.attempt_id === 'string') pendingUploadFailures.set(failureKey(item), item)
    }
  }
  saveUploadFailures()
  sessionStorage.removeItem(queuedStorageKey)
} catch { /* Storage may be unavailable; keep reports in memory. */ }

function savePreparedUploads() {
  try { sessionStorage.setItem(queuedStorageKey, JSON.stringify([...preparedUploads.values()])) } catch { /* Keep metadata in memory. */ }
}

function forgetPreparedUpload(attempt: string) {
  preparedUploads.delete(attempt)
  savePreparedUploads()
}

function abandonUploads() {
  for (const upload of preparedUploads.values()) pendingUploadFailures.set(failureKey(upload), upload)
  saveUploadFailures()
  for (const upload of [...preparedUploads.values()].slice(0, 8)) void reportUploadFailure(upload)
}
window.addEventListener('pagehide', abandonUploads)

function saveUploadFailures() {
  try { sessionStorage.setItem(failureStorageKey, JSON.stringify([...pendingUploadFailures.values()])) } catch { /* Keep reports in memory. */ }
}

function failedUpload(operation: FileOperation): FileOperation {
  return { ...operation, state: 'failed', phase: 'failed', message: 'Upload stopped', error: uploadFailureMessage,
    cancellable: false, finished_at: operation.updated_at, client_failure: true }
}

function reconcileUploadFailure(operation: FileOperation): FileOperation {
  return operation.kind === 'upload' && ['queued', 'running'].includes(operation.state) && operation.attempt_id
    && pendingUploadFailures.has(failureKey({ id: operation.id, attempt_id: operation.attempt_id })) ? failedUpload(operation) : operation
}

function reportUploadFailure(failure: PendingUploadFailure): Promise<FileOperation | undefined> {
  const key = failureKey(failure)
  const existing = reportingUploadFailures.get(key)
  if (existing) return existing
  const reporting = (async () => {
    try {
      const operation = await request<FileOperation>('/api/fs/uploads/failure', {
        method: 'POST', headers: { 'Content-Type': 'application/json' }, body: JSON.stringify(failure), signal: AbortSignal.timeout(2000), keepalive: true,
      })
      pendingUploadFailures.delete(key)
      saveUploadFailures()
      return operation
    } catch (error) {
      if (error instanceof ApiError && error.status === 404) {
        pendingUploadFailures.delete(key)
        saveUploadFailures()
      }
      // The proxy may reject this request too. Retry during task reconciliation.
      return undefined
    } finally { reportingUploadFailures.delete(key) }
  })()
  reportingUploadFailures.set(key, reporting)
  return reporting
}

export const api = {
  previewArchive(path: string, password: string, signal?: AbortSignal) {
    return request<{ entries: ArchivePreviewEntry[] }>('/api/fs/archive/preview', {
      method: 'POST', headers: { 'Content-Type': 'application/json' },
      body: JSON.stringify({ path, password }), signal,
    })
  },
  abandonUploads,
  forgetPreparedUpload,
  reconcileUploadFailure,
  hasPendingUploadFailures: () => pendingUploadFailures.size > 0,
  resolveConflict(id: string, decision: ConflictDecision) {
    return request<FileOperation>(`/api/fs/operations/${encodeURIComponent(id)}/input`, {
      method: 'POST', headers: { 'Content-Type': 'application/json' }, body: JSON.stringify(decision),
    })
  },
  async search(input: SearchRequest, update: (value: SearchUpdate) => void, signal: AbortSignal) {
    const response = await fetch(appPath('/api/fs/search'), {
      method: 'POST', signal,
      headers: { 'Content-Type': 'application/json', 'X-WebFile-CSRF': csrfToken },
      body: JSON.stringify(input),
    })
    if (!response.ok) {
      const body = await response.json().catch(() => ({}))
      throw new ApiError(body.error ?? 'Search failed', response.status)
    }
    if (!response.body) throw new Error('Streaming search is unavailable')
    const reader = response.body.getReader(), decoder = new TextDecoder()
    let pending = '', finished = false
    try {
      while (true) {
        const chunk = await reader.read()
        pending += decoder.decode(chunk.value, { stream: !chunk.done })
        let end: number
        while ((end = pending.indexOf('\n')) >= 0) {
          const line = pending.slice(0, end); pending = pending.slice(end + 1)
          if (!line.trim()) continue
          const value = JSON.parse(line) as SearchUpdate
          if (value.error) throw new Error(value.error)
          update(value); finished ||= value.done
        }
        if (chunk.done) break
      }
      if (!finished) throw new Error('Search connection ended before completion; results are partial')
    } finally { await reader.cancel().catch(() => undefined); reader.releaseLock() }
  },
  health(signal: AbortSignal) {
    return request<HealthStatus>('/api/health', { signal })
  },
  folderSizeDiagnostics(signal: AbortSignal) {
    return request<FolderSizeDiagnostics>('/api/fs/diagnostics/folder-sizes', { signal })
  },

  async session(signal?: AbortSignal) {
    const status = await request<SessionStatus>('/api/session', { signal, redirect: 'manual' }).catch((err: unknown): SessionStatus => {
      if (err instanceof ApiError && err.code === 'authentication_redirect') return { authenticated: false, mode: 'proxy' }
      throw err
    })
    if (!signal?.aborted) setCSRF(status.csrf_token)
    return status
  },

  async login(username: string, password: string) {
    const status = await request<SessionStatus>('/api/login', {
      method: 'POST',
      headers: { 'Content-Type': 'application/json' },
      body: JSON.stringify({ username, password }),
    })
    setCSRF(status.csrf_token)
    return status
  },

  async logout() {
    await request<void>('/api/logout', { method: 'POST' })
    setCSRF('')
  },

  async elevate(password: string) {
    const status = await request<SessionStatus>('/api/elevation', {
      method: 'POST',
      headers: { 'Content-Type': 'application/json' },
      body: JSON.stringify({ password }),
    })
    setCSRF(status.csrf_token)
    return status
  },

  dropElevation(idleOnly: boolean, scope: string) {
    const headers = new Headers({ 'X-WebFile-Elevation-Scope': scope })
    if (idleOnly) headers.set('X-WebFile-Elevation-Idle-Only', '1')
    return request<void>('/api/elevation', { method: 'DELETE', headers })
  },

  async list(path: string, deferFolderSizes = false): Promise<DirectoryResponse> {
    const url = withPath('/api/fs/dir', path)
    const response = await request<Omit<DirectoryResponse, 'entries'> & { entries?: FileEntry[] | null }>(
      deferFolderSizes ? `${url}&defer_folder_sizes=1` : url,
    )
    return { ...response, entries: arrayOrEmpty(response.entries) }
  },

  directoryFolderSizes(token: string, signal: AbortSignal) {
    return request<DirectoryFolderSize[]>(`/api/fs/dir/folder-sizes?${new URLSearchParams({ token })}`, { signal })
  },

  details(path: string, refresh = true, signal?: AbortSignal, options?: { scan?: string; properties?: boolean }) {
    const url = new URL(withPath('/api/fs/details', path), window.location.origin)
    url.searchParams.set('refresh', String(refresh))
    if (options?.scan) url.searchParams.set('scan', options.scan)
    if (options?.properties) url.searchParams.set('properties', 'true')
    return request<FileDetails>(`${url.pathname}${url.search}`, { signal })
  },

  cancelDetails(scan: string) {
    return request<void>(`/api/fs/details?${new URLSearchParams({ scan })}`, { method: 'DELETE' })
  },

  chmod(path: string, mode: string) {
    return request<{ ok: boolean }>('/api/fs/chmod', {
      method: 'POST',
      headers: { 'Content-Type': 'application/json' },
      body: JSON.stringify({ path, mode }),
    })
  },

  chown(path: string, owner: string, group: string) {
    return request<{ ok: boolean }>('/api/fs/chown', {
      method: 'POST',
      headers: { 'Content-Type': 'application/json' },
      body: JSON.stringify({ path, owner, group }),
    })
  },

  readFile(path: string) {
    return request<FileContent>(withPath('/api/fs/file', path))
  },

  documentPreview(path: string, sheet: number, signal: AbortSignal) {
    return request<DocumentPreviewData>(`${withPath('/api/fs/document-preview', path)}&sheet=${sheet}`, { signal })
  },

  async wordPreviewSource(path: string, signal: AbortSignal) {
    const response = await fetch(appPath(withPath('/api/fs/document-preview/word', path)), { signal })
    if (!response.ok) throw new Error('Formatted preview unavailable')
    return response.arrayBuffer()
  },

  contentType(path: string, signal?: AbortSignal) {
    return request<{ path: string; content_type: string }>(withPath('/api/fs/content-type', path), { signal })
  },

  saveFile(path: string, content: string, options?: { etag?: string; createOnly?: boolean; force?: boolean }) {
    const headers = new Headers({ 'Content-Type': 'text/plain; charset=utf-8' })
    if (!options?.force) {
      if (options?.createOnly) headers.set('If-None-Match', '*')
      else if (options?.etag) headers.set('If-Match', options.etag)
    }
    return request<FileContent>(withPath('/api/fs/file', path), {
      method: 'PUT',
      headers,
      body: content,
    })
  },

  mkdir(path: string, workerScope?: string) {
    return request<{ ok: boolean }>('/api/fs/mkdir', {
      method: 'POST',
      headers: operationHeaders(workerScope),
      body: JSON.stringify({ path }),
    })
  },

  rename(from: string, to: string, workerScope?: string) {
    return request<{ ok: boolean }>('/api/fs/rename', {
      method: 'POST',
      headers: operationHeaders(workerScope),
      body: JSON.stringify({ from, to }),
    })
  },

  async queueUpload(dir: string, file: File, workerScope?: string): Promise<PreparedUpload> {
    const attempt = Array.from(crypto.getRandomValues(new Uint8Array(16)), byte => byte.toString(16).padStart(2, '0')).join('')
    const failure = { id: '', attempt_id: attempt }
    preparedUploads.set(attempt, failure)
    savePreparedUploads()
    try {
      const initial = await request<UploadInitResponse>('/api/fs/uploads/init', {
        method: 'POST', headers: operationHeaders(workerScope),
        body: JSON.stringify({ dir, name: file.name, size: file.size, last_modified: file.lastModified, attempt_id: attempt, queued: true }),
      })
      failure.id = initial.operation.id
      savePreparedUploads()
      return { ...initial, attempt }
    } catch (error) {
      pendingUploadFailures.set(attempt, failure)
      saveUploadFailures()
      forgetPreparedUpload(attempt)
      await reportUploadFailure(failure)
      throw error
    }
  },

  async upload(dir: string, file: File, onProgress?: (operation: FileOperation) => void, prepared?: PreparedUpload): Promise<FileOperation> {
    const attempt = prepared?.attempt ?? Array.from(crypto.getRandomValues(new Uint8Array(16)), byte => byte.toString(16).padStart(2, '0')).join('')
    let operation: FileOperation | undefined
    try {
      const initial = prepared ?? await request<UploadInitResponse>('/api/fs/uploads/init', {
        method: 'POST',
        headers: { 'Content-Type': 'application/json' },
        body: JSON.stringify({ dir, name: file.name, size: file.size, last_modified: file.lastModified, attempt_id: attempt }),
      })
      let upload = initial.upload
      operation = initial.operation
      let currentOperation = initial.operation
      onProgress?.(operation)
      const headers = new Headers({ 'Content-Type': 'application/octet-stream' })
      if (upload.offset > 0) headers.set('X-WebFile-Upload-Prefix', await uploadPrefixDigest(file, upload.offset))
      // Even empty files and fully staged resumes need one publication request.
      for (;;) {
        if (currentOperation.paused) {
          await new Promise(resolve => setTimeout(resolve, 1000))
          const status = await request<{ operations: FileOperation[] }>('/api/fs/operations')
          const latest = status.operations.find(item => item.id === currentOperation.id)
          if (!latest || !['queued', 'running'].includes(latest.state) || latest.attempt_id !== currentOperation.attempt_id) throw new Error('Upload is no longer active')
          currentOperation = latest
          onProgress?.(latest)
          continue
        }
        const end = Math.min(upload.offset + uploadChunkSize, upload.size)
        const query = new URLSearchParams({ id: upload.id, offset: String(upload.offset), attempt_id: currentOperation.attempt_id ?? attempt })
        let result: UploadChunkResponse
        try {
          result = await request<UploadChunkResponse>(`/api/fs/uploads/chunk?${query}`, {
            method: 'PUT', headers, body: file.slice(upload.offset, end),
          })
        } catch (error) {
          if (error instanceof ApiError && error.code === 'operation_paused') {
            currentOperation = { ...currentOperation, paused: true }
            onProgress?.(currentOperation)
            continue
          }
          throw error
        }
        headers.delete('X-WebFile-Upload-Prefix')
        upload = result.upload
        operation = result.operation
        currentOperation = result.operation
        onProgress?.(currentOperation)
        if (upload.offset >= upload.size) break
      }
      return currentOperation
    } catch (error) {
      const failure = { id: operation?.id ?? '', attempt_id: operation?.attempt_id ?? attempt }
      pendingUploadFailures.set(failureKey(failure), failure)
      saveUploadFailures()
      if (operation) onProgress?.(failedUpload({ ...operation, attempt_id: operation.attempt_id ?? attempt }))
      const reported = await reportUploadFailure(failure)
      if (reported) onProgress?.(reported)
      throw error
    } finally {
      if (prepared) forgetPreparedUpload(attempt)
    }
  },

  startOperation(kind: 'copy' | 'move' | 'delete' | 'extract' | 'archive' | 'compress' | 'calculate_size', sources: string[], destination?: string, options?: OperationOptions, workerScope?: string) {
    return this.startOperationRequest({ kind, sources, destination, ...options }, workerScope)
  },

  startOperationRequest(operation: FileOperationRequest, workerScope?: string) {
    return request<FileOperation>('/api/fs/operations', {
      method: 'POST',
      headers: operationHeaders(workerScope),
      body: JSON.stringify(operation),
    })
  },

  startExtractions(sources: string[], destination: string | null, layout: 'separate_directories' | 'here', existingFiles: 'skip' | 'overwrite', deleteArchive: boolean, workerScope?: string) {
    return request<{ operations: FileOperation[] }>('/api/fs/operations', {
      method: 'POST',
      headers: operationHeaders(workerScope),
      body: JSON.stringify({
        kind: 'extract',
        sources,
        ...(destination === null ? { extract_beside_source: true } : { destination }),
        extract_layout: layout,
        existing_files: existingFiles,
        delete_archive: deleteArchive,
      }),
    })
  },

  async operations({ reconcile = true, signal }: { reconcile?: boolean; signal?: AbortSignal } = {}) {
    if (reconcile) await Promise.all([...pendingUploadFailures.values()].slice(0, 8).map(reportUploadFailure))
    const response = await request<{ operations?: FileOperation[] | null; elevated_work_in_progress?: boolean; elevation_scope?: string }>('/api/fs/operations', { signal })
    const operations = arrayOrEmpty(response.operations)
    return { operations: reconcile ? operations.map(reconcileUploadFailure) : operations,
      elevatedWorkInProgress: response.elevated_work_in_progress, elevationScope: response.elevation_scope }
  },

  undoOperation(id: string) {
    return request<FileOperation>(`/api/fs/operations/${encodeURIComponent(id)}/undo`, { method: 'POST' })
  },

  cancelOperation(id: string) {
    return request<{ ok: boolean }>('/api/fs/operations/cancel', {
      method: 'POST',
      headers: { 'Content-Type': 'application/json' },
      body: JSON.stringify({ id }),
    })
  },

  setOperationPaused(id: string, paused: boolean, workerScope?: string) {
    return request<FileOperation>(`/api/fs/${workerScope ? 'jobs' : 'operations'}/${encodeURIComponent(id)}/${paused ? 'pause' : 'resume'}`, {
      method: 'POST', headers: workerScope ? { 'X-WebFile-Worker-Scope': workerScope } : undefined,
    })
  },

  startQueuedTask(id: string) {
    return request<FileOperation>(`/api/fs/operations/${encodeURIComponent(id)}/start`, { method: 'POST' })
  },

  reorderOperation(id: string, direction: 'up' | 'down') {
    return request<FileOperation>(`/api/fs/operations/${encodeURIComponent(id)}/reorder`, {
      method: 'POST',
      headers: { 'Content-Type': 'application/json' },
      body: JSON.stringify({ direction }),
    })
  },

  clearOperationHistory() {
    return request<{ removed: number }>('/api/fs/operations/history?scope=file_tasks', {
      method: 'DELETE',
    })
  },

  removeOperationHistory(id: string) {
    return request<{ removed: boolean }>(`/api/fs/operations/${encodeURIComponent(id)}`, {
      method: 'DELETE',
    })
  },

  removeJobHistory(workerScope: string, jobs: JobHistoryRef[], signal: AbortSignal) {
    return request<{ removed: JobHistoryRef[] }>('/api/fs/jobs/remove-history', {
      method: 'POST',
      headers: { 'Content-Type': 'application/json', 'X-WebFile-Worker-Scope': workerScope },
      body: JSON.stringify({ jobs }),
      signal,
    })
  },

  startThumbnailScan(workerScope: string, path: string) {
    return request<FileOperation>('/api/fs/jobs/thumbnail-scan', {
      method: 'POST',
      headers: { 'Content-Type': 'application/json', 'X-WebFile-Worker-Scope': workerScope },
      body: JSON.stringify({ path }),
    })
  },

  maintenanceSuspension(workerScope: string, signal: AbortSignal) {
    return request<MaintenanceSuspension>('/api/fs/jobs/suspension', { headers: { 'X-WebFile-Worker-Scope': workerScope }, signal })
  },

  setMaintenanceSuspension(workerScope: string, worker: keyof MaintenanceSuspension, suspended: boolean, signal: AbortSignal) {
    return request<MaintenanceSuspension>('/api/fs/jobs/suspension', {
      method: 'PUT', headers: { 'Content-Type': 'application/json', 'X-WebFile-Worker-Scope': workerScope }, body: JSON.stringify({ worker, suspended }), signal,
    })
  },

  managedSizeSettings(workerScope: string, signal?: AbortSignal) {
    return request<ManagedSizeSettings>('/api/fs/jobs/managed-sizes', { headers: { 'X-WebFile-Worker-Scope': workerScope }, signal })
  },

  managedSizeSchedule(workerScope: string, signal: AbortSignal) {
    return request<ManagedSizeScheduledCheck[]>('/api/fs/jobs/managed-sizes/schedule', { headers: { 'X-WebFile-Worker-Scope': workerScope }, signal })
  },

  retryThumbnail(workerScope: string, path: string, signal: AbortSignal) {
    return request<VideoThumbnailJob | null>('/api/fs/jobs/retry-thumbnail', {
      method: 'POST', headers: { 'Content-Type': 'application/json', 'X-WebFile-Worker-Scope': workerScope },
      body: JSON.stringify({ path }), signal,
    })
  },

  managedSizeStatus(workerScope: string, path: string, signal?: AbortSignal) {
    return request<ManagedSizeStatus>(`/api/fs/jobs/managed-sizes?${new URLSearchParams({ path })}`, {
      headers: { 'X-WebFile-Worker-Scope': workerScope }, signal,
    })
  },

  setManagedSizes(workerScope: string, enabled: boolean) {
    return request<ManagedSizeSettings>('/api/fs/jobs/managed-sizes', {
      method: 'PUT',
      headers: { 'Content-Type': 'application/json', 'X-WebFile-Worker-Scope': workerScope },
      body: JSON.stringify({ enabled }),
    })
  },

  stopManagingSize(workerScope: string, path: string) {
    return request<ManagedSizeSettings>(`/api/fs/jobs/managed-sizes?${new URLSearchParams({ path })}`, {
      method: 'DELETE', headers: { 'X-WebFile-Worker-Scope': workerScope },
    })
  },

  extract(path: string, destination: string) {
    return this.startOperation('extract', [path], destination)
  },

  submitOperationPassword(id: string, password: string) {
    return request<{ ok: boolean }>(`/api/fs/operations/${encodeURIComponent(id)}/password`, {
      method: 'POST',
      headers: { 'Content-Type': 'application/json' },
      body: JSON.stringify({ password }),
    })
  },

  preferences() {
    return request<Preferences>('/api/preferences')
  },

  savePreferences(preferences: Preferences) {
    return request<Preferences>('/api/preferences', {
      method: 'PUT',
      headers: { 'Content-Type': 'application/json' },
      body: JSON.stringify(preferences),
    })
  },

  downloadUrl(path: string) {
    return appPath(withPath('/api/fs/download', path))
  },

  operationDownloadUrl(id: string) {
    return appPath(`/api/fs/operations/${encodeURIComponent(id)}/download`)
  },

  previewUrl(path: string) {
    return appPath(`${withPath('/api/fs/download', path)}&inline=true`)
  },

  thumbnailUrl(path: string, width = 320, height = 320, version?: string) {
    const query = new URLSearchParams({ path, width: String(width), height: String(height) })
    if (version !== undefined) query.set('version', version)
    return appPath(`/api/fs/thumbnail?${query}`)
  },

  async requestThumbnail(path: string, options: { width?: number; height?: number; signal?: AbortSignal } = {}): Promise<{ url?: string; job?: VideoThumbnailJob }> {
    const response = await fetch(this.thumbnailUrl(path, options.width, options.height), { signal: options.signal })
    if (response.status === 202) {
      return response.json() as Promise<{ job: VideoThumbnailJob }>
    }
    if (!response.ok) throw new ApiError(`${response.status} ${response.statusText}`, response.status)
    return { url: URL.createObjectURL(await response.blob()) }
  },

  queueVideoThumbnails(paths: string[], width = 320, height = 320) {
    return request<{ jobs: VideoThumbnailJob[] }>('/api/fs/thumbnails/queue', {
      method: 'POST',
      headers: { 'Content-Type': 'application/json' },
      body: JSON.stringify({ paths, width, height }),
    })
  },

  async thumbnailJobs(workerScope: string): Promise<{ jobs: VideoThumbnailJob[] }> {
    const response = await request<{ jobs?: VideoThumbnailJob[] | null }>('/api/fs/thumbnails/jobs', { headers: { 'X-WebFile-Worker-Scope': workerScope } })
    return { jobs: arrayOrEmpty(response.jobs) }
  },

  thumbnailFailures(workerScope: string, options: { query: string; locale: string; oldestFirst: boolean; cursor?: ThumbnailFailureCursor; asOf?: string }, signal: AbortSignal) {
    const search = new URLSearchParams()
    if (options.query) {
      search.set('search', options.query)
      search.set('locale', options.locale)
    }
    if (options.oldestFirst) search.set('oldest_first', 'true')
    if (options.cursor) {
      search.set('cursor_at', options.cursor.updated_at)
      search.set('cursor_path', options.cursor.path)
    }
    if (options.asOf) search.set('as_of', options.asOf)
    return request<{ failures: ThumbnailFailure[]; next?: ThumbnailFailureCursor; as_of: string }>(
      `/api/fs/thumbnails/failures${search.size ? `?${search}` : ''}`, { headers: { 'X-WebFile-Worker-Scope': workerScope }, signal },
    )
  },

  dismissThumbnailFailure(workerScope: string, failure: ThumbnailFailure, signal: AbortSignal) {
    const search = new URLSearchParams({ updated_at: failure.updated_at })
    return request<void>(`/api/fs/thumbnails/failures/${encodeURIComponent(failure.id)}?${search}`, {
      method: 'DELETE', headers: { 'X-WebFile-Worker-Scope': workerScope }, signal,
    })
  },

  cancelThumbnailJob(workerScope: string, id: string) {
    return request<{ ok: boolean }>(`/api/fs/thumbnails/jobs/${encodeURIComponent(id)}`, {
      method: 'DELETE', headers: { 'X-WebFile-Worker-Scope': workerScope },
    })
  },

  setThumbnailJobPaused(workerScope: string, id: string, paused: boolean) {
    return request<VideoThumbnailJob>(`/api/fs/thumbnails/jobs/${encodeURIComponent(id)}/${paused ? 'pause' : 'resume'}`, {
      method: 'POST', headers: { 'X-WebFile-Worker-Scope': workerScope },
    })
  },
}
