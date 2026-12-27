import type { FileOperation, VideoThumbnailJob } from '@/types/files'

const activeStates = ['queued', 'preparing', 'awaiting_input', 'running', 'cancelling', 'cleaning_up']

export function isActiveOperation(operation: FileOperation) {
  return activeStates.includes(operation.state)
}

export function isBackgroundOperation(operation: FileOperation) {
  return operation.kind === 'calculate_size' || isMaintenanceJob(operation)
}

export function isMaintenanceJob(operation: FileOperation) {
  return operation.kind === 'generate_thumbnails' || operation.kind === 'refresh_folder_sizes'
}

export function isActiveThumbnailJob(job: VideoThumbnailJob) {
  return ['settling', 'queued', 'probing', 'generating', 'publishing'].includes(job.state)
}

export function operationLabel(operation: FileOperation) {
  const path = operation.sources?.[0]
  const noun = operation.sources?.length === 1 ? path?.split('/').pop() || path : `${operation.sources?.length ?? 0} items`
  const kind = operation.kind === 'generate_thumbnails' ? 'Generate video thumbnails' : operation.kind.replaceAll('_', ' ')
  return `${kind.charAt(0).toUpperCase()}${kind.slice(1)} ${noun ?? ''}`.trim()
}

export function operationStateLabel(operation: FileOperation) {
  if (operation.worker_suspended && isActiveOperation(operation)) return 'worker suspended'
  if (operation.paused) return operation.state === 'queued' ? 'held' : 'paused'
  if (operation.kind === 'archive' && (operation.phase === 'downloaded' || operation.phase === 'unavailable')) return operation.phase
  return operation.state.replaceAll('_', ' ')
}
