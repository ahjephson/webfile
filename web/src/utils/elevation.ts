import { ApiError } from '@/api/client'
import type { FileOperation } from '@/types/files'
import { isMaintenanceJob } from '@/utils/workItems'

const filesystemPermissionDenied = 'filesystem_permission_denied'

export type ElevationRequest = { reason: string; afterElevating?: () => void }

export function isFilesystemPermissionError(error: unknown) {
  return error instanceof ApiError && error.status === 403 && error.code === filesystemPermissionDenied
}

export function taskElevationRequest(operation: FileOperation): ElevationRequest | null {
  if (operation.state !== 'failed' || operation.error_code !== filesystemPermissionDenied ||
      operation.elevated || operation.cleanup_error || isMaintenanceJob(operation)) return null
  const reason = operation.kind === 'delete' && operation.items_done > 0
    ? 'Delete stopped because access was denied. Some items were already deleted. Review what remains before trying again.'
    : 'The task stopped because access was denied. Review the affected items before trying again.'
  return { reason }
}
