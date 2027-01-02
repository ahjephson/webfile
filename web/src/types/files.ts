export type FolderSizeStaleReason = 'changed' | 'age' | 'refresh_failed' | 'restored'

interface FolderSizeState {
  size_status?: 'ready' | 'calculating' | 'error'
  size_incomplete?: boolean
  size_refreshing?: boolean
  size_stale_reason?: FolderSizeStaleReason
  size_calculated_at?: string
  size_stale_at?: string
  size_expires_at?: string
  size_retry_at?: string
  size_managed?: boolean
  size_needs_attention?: boolean
}

export interface ManagedSizeSettings {
  enabled: boolean
  roots: string[]
}

export interface ManagedSizeScheduledCheck {
  path: string
  due_at: string
}

export interface MaintenanceSuspension {
  thumbnails: boolean
  folder_sizes: boolean
}

export interface ManagedSizeStatus {
  path: string
  root?: string
  status: 'unmanaged' | 'paused' | 'suspended' | 'attention' | 'refreshing' | 'waiting_for_subfolders' | 'up_to_date' | 'queued' | 'no_cached_total' | 'stale'
  size?: number
  calculated_at?: string
  diagnostic?: string
  job_id?: string
  issues?: { path: string; reason: string }[]
  more_issues?: boolean
}

export interface FileEntry extends FolderSizeState {
  name: string
  path: string
  is_dir: boolean
  size: number
  modified: string
  mode: string
  uid?: number
  gid?: number
  can_navigate?: boolean
  can_read?: boolean
}

export interface DirectoryResponse {
  path: string
  entries: FileEntry[]
  single_root_path?: string
  folder_sizes?: { status: 'deferred'; token: string }
}

export interface DirectoryFolderSize extends FolderSizeState {
  path: string
  size: number
}

export interface SearchRequest {
  path: string
  query: string
  wildcard: boolean
  case_sensitive: boolean
  kind: 'all' | 'files' | 'folders'
  show_hidden: boolean
}
export interface SearchUpdate {
  entry?: FileEntry
  scanned: number
  skipped: number
  truncated: boolean
  done: boolean
  error?: string
}

export interface FileContent {
  path: string
  content: string
  modified: string
  etag: string
}

export interface FileDetails extends FolderSizeState {
  path: string
  name: string
  is_dir: boolean
  is_symlink: boolean
  size: number
  modified: string
  mode: string
  mode_octal: string
  uid: number
  gid: number
  owner: string
  group: string
  link_target?: string
  properties?: {
    audio?: {
      codec: string
      container?: string
      duration_seconds?: number
      sample_rate_hz?: number
      channels?: number
      bitrate_bps?: number
      title?: string
      artist?: string
      album?: string
      track?: string
    }
    image?: {
      format: string
      width: number
      height: number
      color_model?: string
    }
    video?: {
      width: number
      height: number
      duration_seconds?: number
      codec?: string
      container: string
    }
  }
  size_error?: string
}

export interface ThumbnailSettings {
  images_enabled: boolean
  videos_enabled: boolean
  scan_video_thumbnails: boolean
  image_workers: number
  video_workers: number
  video_ffmpeg_threads: number
  video_timeout_seconds: number
  max_queued: number
}

export interface Preferences {
  thumbnails?: ThumbnailSettings
  sort_field?: 'name' | 'modified' | 'size' | 'type'
  sort_direction?: 'asc' | 'desc'
  view_mode?: 'list' | 'grid'
  grid_size?: 'small' | 'medium' | 'large'
  show_hidden?: boolean
  hide_inaccessible?: boolean
  theme?: 'system' | 'dark' | 'light'
  editor_word_wrap?: boolean
  editor_font_size?: number
  editor_line_numbers?: boolean
  editor_show_whitespace?: boolean
  editor_minimap?: boolean
  editor_toolbar?: 'compact' | 'rich'
  editor_markdown_preview?: boolean
  copy_chunk_mib?: 1 | 4 | 16 | 64
  skip_missing_sources?: boolean
  compress_default_format?: ArchiveFormat
  extract_existing_files?: 'skip' | 'overwrite'
  extract_delete_archive?: boolean
}

export type ArchiveFormat = 'zip' | '7z' | 'tar' | 'tar.gz'

export interface CompressionOptions {
  seven_zip?: SevenZipOptions
  format: ArchiveFormat
  level?: number
  password?: string
  encrypt_names?: boolean
}

export interface SevenZipOptions {
  method?: 'LZMA2' | 'LZMA'
  dictionary_mib?: number
  word_size?: number
  solid_block_mib?: number
  threads?: number
}

export type OperationOptions = Pick<Preferences, 'copy_chunk_mib' | 'skip_missing_sources'> & { compression?: CompressionOptions }

export type FileOperationRequest = Partial<OperationOptions> & {
  kind: 'copy' | 'move' | 'delete' | 'extract' | 'archive' | 'compress' | 'calculate_size'
  sources: string[]
  destination?: string
  existing_files?: 'skip' | 'overwrite'
  delete_archive?: boolean
}

export interface PreviewCellStyle {
  bold?: boolean
  italic?: boolean
  underline?: boolean
  color?: string
  background?: string
  align?: 'left' | 'center' | 'right'
}

export interface WorkbookChart {
  kind: 'bar' | 'horizontal-bar' | 'line' | 'area' | 'pie' | 'doughnut'
  title?: string
  labels: string[]
  series: { name?: string; color?: string; values: (number | null)[] }[]
  stacked?: boolean
  value_format?: 'percent'
  currency?: string
  currency_suffix?: boolean
  fraction_digits?: { minimum: number; maximum: number }
}

export interface DocumentPreviewData {
  rows?: string[][]
  sheets?: string[]
  blocks?: { text?: string; heading?: number; table?: string[][] }[]
  styles?: Record<number, PreviewCellStyle>
  cell_styles?: Record<number, Record<number, number>>
  merges?: { row: number; column: number; rows: number; columns: number }[]
  charts?: WorkbookChart[]
  charts_partial?: boolean
  truncated?: boolean
}

export interface UploadSession {
  id: string
  path: string
  name: string
  size: number
  offset: number
  updated_at: string
  operation_id: string
}

export type OperationState = 'queued' | 'preparing' | 'awaiting_input' | 'running' | 'cancelling' | 'cleaning_up' | 'completed' | 'failed' | 'cancelled' | 'interrupted'

export interface FileOperation {
  elevated?: boolean
  elevation_ended?: boolean
  diagnostics?: { phase?: string; detail?: string; warning?: boolean }[]
  undo_available?: boolean
  undo_expires_at?: string
  undo_reason?: string
  paused?: boolean
  worker_suspended?: boolean
  maintenance_yielded?: boolean
  folder_check?: {
    folder: string
    reason: 'change' | 'discovery' | 'periodic' | 'restart'
    changed?: string
  }
  upcoming_folder_checks?: string[]
  size_rollup_root?: string
  attempt_id?: string
  client_failure?: boolean
  input?: TransferConflict
  id: string
  kind: 'copy' | 'move' | 'delete' | 'extract' | 'archive' | 'upload' | string
  sources?: string[]
  skipped_sources?: string[]
  destination?: string
  state: OperationState
  phase?: string
  message?: string
  error?: string
  error_code?: string
  elevation_retry?: FileOperationRequest
  progress_done: number
  progress_total: number
  progress_unit?: 'bytes' | 'items' | 'percent'
  bytes_done: number
  bytes_total: number
  bytes_per_second?: number | null
  items_per_second?: number | null
  eta_seconds?: number | null
  items_done: number
  items_total: number
  queue_position?: number
  cancellable: boolean
  cleanup_policy?: string
  cleanup_error?: string
  started_at: string
  updated_at: string
  finished_at?: string
}

export interface TransferConflict {
  revision: string
  source: FileEntry
  destination: FileEntry
  category: 'files' | 'folders' | 'type_mismatch' | 'missing_source'
  choices: ConflictChoice[]
  changed: boolean
}
export type ConflictChoice = 'skip' | 'keep_both' | 'replace' | 'merge'
export interface ConflictDecision {
  revision: string
  choice: ConflictChoice
  apply_remaining: boolean
}

export type VideoThumbnailState = 'settling' | 'queued' | 'probing' | 'generating' | 'publishing' | 'ready' | 'failed' | 'cancelled'

export interface VideoThumbnailJob {
  paused?: boolean
  scan_parent?: string
  id: string
  path: string
  name: string
  state: VideoThumbnailState
  queue_position?: number
  error?: string
  failure_phase?: string
  failure_history?: 'pending' | 'stored' | 'unavailable'
  diagnostic?: string
  cancellable: boolean
  started_at?: string
  updated_at: string
  finished_at?: string
}

export interface ThumbnailFailure {
  id: string
  path: string
  scan_parent?: string
  phase: string
  error: string
  diagnostic?: string
  updated_at: string
  occurrences: number
}

export interface JobHistoryRef {
  kind: 'calculate_size' | 'video_thumbnail' | 'generate_thumbnails' | 'refresh_folder_sizes'
  id: string
  updated_at: string
  path?: string
}

export type ThumbnailFailureCursor = Pick<ThumbnailFailure, 'path' | 'updated_at'>
