import { expect, test, type WebSocketRoute } from '@playwright/test'
import { openJobs, selectTask, taskRow } from './task-views'

const queued = {
  id: 'video-job', path: '/Files/movie.mp4', name: 'movie.mp4', state: 'queued',
  cancellable: true, queue_position: 2, updated_at: '2000-01-01T00:00:00.000000001Z',
}

test('cancelling a stale queued thumbnail refreshes a job that has already finished', async ({ page }) => {
  let finished = false
  await page.route('**/api/fs/dir**', route => route.fulfill({ json: { path: '/Files', entries: [], single_root_path: '/Files' } }))
  await page.route('**/api/fs/thumbnails/jobs', route => route.fulfill({ json: { jobs: finished ? [] : [queued] } }))
  await page.route('**/api/fs/thumbnails/jobs/video-job', route => {
    finished = true
    return route.fulfill({ status: 404, json: { error: 'video thumbnail job is not active' } })
  })
  await page.goto('/')
  const jobs = await openJobs(page)
  const detail = await selectTask(jobs, 'Video thumbnail · movie.mp4')
  await detail.getByRole('button', { name: 'Cancel', exact: true }).click()
  await expect(taskRow(jobs, 'Video thumbnail · movie.mp4')).toHaveCount(0)
  await expect(page.getByText('Could not cancel thumbnail', { exact: true })).toHaveCount(0)
})

test('thumbnail jobs reconcile a lost terminal event while the modal stays open', async ({ page }) => {
  let finished = false
  await page.route('**/api/fs/dir**', route => route.fulfill({ json: { path: '/Files', entries: [], single_root_path: '/Files' } }))
  await page.route('**/api/fs/thumbnails/jobs', route => route.fulfill({ json: { jobs: finished ? [] : [queued] } }))
  await page.goto('/')
  const jobs = await openJobs(page)
  await expect(taskRow(jobs, 'Video thumbnail · movie.mp4')).toBeVisible()
  finished = true
  await expect(taskRow(jobs, 'Video thumbnail · movie.mp4')).toHaveCount(0, { timeout: 10000 })
})

test('a delayed thumbnail list cannot restore queued state over a newer terminal event', async ({ page }) => {
  let socket: WebSocketRoute | undefined
  await page.routeWebSocket('**/api/fs/ws', ws => { socket = ws })
  let hold = false
  let captured = false
  let released = false
  let release = () => {}
  const pending = new Promise<void>(resolve => { release = resolve })
  await page.route('**/api/fs/dir**', route => route.fulfill({ json: { path: '/Files', entries: [], single_root_path: '/Files' } }))
  await page.route('**/api/fs/thumbnails/jobs', async route => {
    if (hold) { captured = true; await pending }
    await route.fulfill({ json: { jobs: [queued] } })
    if (hold) released = true
  })
  await page.goto('/')
  await expect.poll(() => !!socket).toBe(true)
  await expect(page.getByRole('button', { name: 'Jobs (1 active or queued)', exact: true })).toBeVisible()
  hold = true
  const jobs = await openJobs(page)
  await expect.poll(() => captured).toBe(true)
  socket!.send(JSON.stringify({ type: 'thumbnail-job-updated', thumbnail_job: { ...queued, state: 'ready', cancellable: false, updated_at: '2000-01-01T00:00:00.000000002Z' } }))
  await expect(taskRow(jobs, 'Video thumbnail · movie.mp4')).toHaveCount(0)
  release()
  await expect.poll(() => released).toBe(true)
  await expect(taskRow(jobs, 'Video thumbnail · movie.mp4')).toHaveCount(0)
})

test('the Jobs modal restores the selected job and scroll position on a narrow screen', async ({ page }) => {
  await page.setViewportSize({ width: 390, height: 720 })
  await page.route('**/api/fs/dir**', route => route.fulfill({ json: { path: '/Files', entries: [], single_root_path: '/Files' } }))
  await page.route('**/api/fs/operations', route => route.fulfill({ json: { operations: [] } }))
  await page.route('**/api/fs/thumbnails/jobs', route => route.fulfill({ json: { jobs: [] } }))
  await page.route('**/api/fs/thumbnails/failures', route => route.fulfill({ json: {
    failures: Array.from({ length: 30 }, (_, index) => ({
      id: `failure-${index}`, path: `/Files/movie-${index}.mp4`, phase: 'generating',
      error: 'Could not read the video duration.', occurrences: 1,
      updated_at: new Date(Date.UTC(2026, 11, 20, 0, 0, 30 - index)).toISOString(),
    })),
  } }))
  await page.goto('/')
  const jobs = await openJobs(page)
  const list = jobs.getByRole('region', { name: 'Job results' })
  const row = taskRow(jobs, 'Video thumbnail · movie-24.mp4')
  await row.scrollIntoViewIfNeeded()
  await expect.poll(() => list.evaluate(element => element.scrollTop)).toBeGreaterThan(500)
  const offset = await list.evaluate(element => element.scrollTop)
  await row.click()
  await expect(jobs.getByRole('heading', { name: 'Video thumbnail · movie-24.mp4' })).toBeVisible()
  await expect(list).toBeHidden()
  await jobs.getByRole('button', { name: 'Close', exact: true }).click()
  await page.reload()
  await openJobs(page)
  await expect(jobs.getByRole('heading', { name: 'Video thumbnail · movie-24.mp4' })).toBeVisible()
  await jobs.getByRole('button', { name: 'Back to results', exact: true }).click()
  await expect(row).toBeFocused()
  await expect.poll(() => list.evaluate(element => element.scrollTop)).toBeCloseTo(offset, 0)
})
