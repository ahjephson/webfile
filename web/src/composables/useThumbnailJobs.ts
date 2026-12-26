import { onBeforeUnmount, ref, watch } from 'vue'
import { api, ApiError } from '@/api/client'
import type { JobHistoryRef, VideoThumbnailJob } from '@/types/files'

const active = (job: VideoThumbnailJob) => ['settling', 'queued', 'probing', 'generating', 'publishing'].includes(job.state)
const recentFailureLifetime = 5 * 60 * 1000

export function compareThumbnailTimestamps(left: string, right: string) {
  const milliseconds = Date.parse(left) - Date.parse(right)
  if (milliseconds !== 0) return milliseconds
  const fraction = (value: string) => (value.match(/\.(\d+)(?:Z|[+-]\d{2}:\d{2})$/)?.[1] ?? '').padEnd(9, '0')
  return Number(fraction(left)) - Number(fraction(right))
}

function newer(left: VideoThumbnailJob, right: VideoThumbnailJob) {
  const order = compareThumbnailTimestamps(left.updated_at, right.updated_at)
  if (order !== 0) return order > 0
  return right.failure_history === 'pending' && (left.failure_history === 'stored' || left.failure_history === 'unavailable')
}

export function createThumbnailJobs(workerScope: () => string) {
  const jobs = ref<VideoThumbnailJob[]>([])
  const dismissedThrough = new Map<string, { updatedAt: string; expiresAt: number }>()
  let loadRevision = 0
  let timer: ReturnType<typeof setInterval> | undefined
  let loading = false
  let disposed = false

  function isDismissed(job: VideoThumbnailJob) {
    const cutoff = dismissedThrough.get(job.path)
    return job.state === 'failed' && cutoff !== undefined && cutoff.expiresAt > Date.now() &&
      compareThumbnailTimestamps(job.updated_at, cutoff.updatedAt) <= 0
  }

  function pruneDismissedFailures(now: number) {
    for (const [path, cutoff] of dismissedThrough) {
      if (cutoff.expiresAt <= now) dismissedThrough.delete(path)
    }
  }

  async function load() {
    pruneDismissedFailures(Date.now())
    const revision = ++loadRevision
    const before = new Map(jobs.value.map(job => [job.id, job]))
    const loaded = (await api.thumbnailJobs(workerScope())).jobs
    if (disposed || revision !== loadRevision) return
    const current = new Map(jobs.value.map(job => [job.id, job]))
    const ids = new Set(loaded.map(job => job.id))
    jobs.value = [
      ...loaded.map(job => {
        const existing = current.get(job.id)
        return existing && newer(existing, job) ? existing : job
      }),
      // A list captured before a realtime update must not erase that update.
      ...jobs.value.filter(job => !ids.has(job.id) && before.get(job.id) !== job),
    ].filter(job => !isDismissed(job))
  }

  function update(job: VideoThumbnailJob) {
    if (isDismissed(job)) return
    const previous = jobs.value.find(current => current.id === job.id)
    if (previous && newer(previous, job)) return
    jobs.value = [job, ...jobs.value.filter(current => current.id !== job.id)]
  }

  function resetScope() {
    loadRevision++
    dismissedThrough.clear()
    jobs.value = []
  }

  async function cancel(scope: string, id: string) {
    try {
      await api.cancelThumbnailJob(scope, id)
    } catch (err) {
      if (!(err instanceof ApiError) || err.status !== 404) throw err
      await load()
      // Completion/removal can legitimately race with the user's click.
      if (jobs.value.some(job => job.id === id && active(job))) throw err
      return
    }
    await load()
  }

  function forgetRemovedJobHistory(removed: JobHistoryRef[]) {
    const thumbnails = removed.filter(job => job.kind === 'video_thumbnail')
    if (!thumbnails.length) return
    const versions = new Map(thumbnails.map(job => [job.id, job.updated_at]))
    // The live queue retains failures for five minutes. Ignore any delayed event
    // for a version covered by a successful dismissal during that window.
    const now = Date.now()
    pruneDismissedFailures(now)
    for (const { path, updated_at } of thumbnails) {
      if (!path) continue
      const previous = dismissedThrough.get(path)
      if (!previous || compareThumbnailTimestamps(updated_at, previous.updatedAt) > 0) {
        dismissedThrough.set(path, { updatedAt: updated_at, expiresAt: now + recentFailureLifetime })
      }
    }
    loadRevision++
    jobs.value = jobs.value.filter(job => job.state !== 'failed' || versions.get(job.id) !== job.updated_at && !isDismissed(job))
  }

  watch(() => jobs.value.some(job => active(job) || job.failure_history === 'pending' || ['ready', 'cancelled'].includes(job.state)), running => {
    if (timer !== undefined) clearInterval(timer)
    timer = running ? setInterval(async () => {
      if (loading) return
      loading = true
      try { await load() } catch { /* Reconnect and the next tick retry. */ }
      finally { loading = false }
    }, 5000) : undefined
  })
  onBeforeUnmount(() => {
    disposed = true
    if (timer !== undefined) clearInterval(timer)
  })
  return { jobs, load, update, resetScope, cancel, forgetRemovedJobHistory }
}
