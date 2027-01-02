import { ApiError } from '@/api/client'
import type { FileOperation } from '@/types/files'
import { isMaintenanceJob, operationLabel } from '@/utils/workItems'

const filesystemPermissionDenied = 'filesystem_permission_denied'

export type ElevationRequest = { reason: string; retry?: boolean; afterElevating?: (scope: string) => void }

export function isFilesystemPermissionError(error: unknown) {
  return error instanceof ApiError && error.status === 403 && error.code === filesystemPermissionDenied
}

export function taskElevationRequest(operation: FileOperation, retry?: (scope: string) => void): ElevationRequest | null {
  if (operation.state !== 'failed' || operation.error_code !== filesystemPermissionDenied ||
      operation.elevated || operation.cleanup_error || isMaintenanceJob(operation)) return null
  const label = operationLabel(operation)
  const partialDelete = operation.kind === 'delete' && operation.items_done > 0
  const progress = partialDelete ? ' Some items were already deleted.' : ''
  const next = retry ? (partialDelete ? ' Elevate to continue deleting the remaining items.' : ' Elevate to retry this task.')
    : ' Review the affected items before trying again.'
  return { reason: `“${label}” stopped because access was denied.${progress}${next}`, retry: !!retry, afterElevating: retry }
}
