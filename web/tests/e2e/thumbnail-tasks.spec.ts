import { expect, test, type WebSocketRoute } from '@playwright/test'
import { openJobs, openTaskHistory, selectTask, taskRow } from './task-views'
import { featureFixture } from './feature-fixture'

const queued = {
  id: 'video-job', path: '/Files/movie.mp4', name: 'movie.mp4', state: 'queued',
  cancellable: true, queue_position: 2, updated_at: '2000-01-01T00:00:00.000000001Z',
}

test('pauses and resumes a single running job from its details', async ({ page }) => {
  const timestamp = new Date().toISOString()
  const job = { id: 'managed', kind: 'refresh_folder_sizes', sources: ['/Files/media'], cancellable: true,
    state: 'running', started_at: timestamp, updated_at: timestamp, paused: false }
  const thumbnail = { ...queued, state: 'generating', started_at: timestamp, updated_at: timestamp, paused: false }
  await page.route('**/api/fs/operations', route => route.fulfill({ json: { operations: [job] } }))
  await page.route('**/api/fs/thumbnails/jobs', route => route.fulfill({ json: { jobs: [thumbnail] } }))
  for (const [endpoint, item] of [['/jobs/managed', job], ['/thumbnails/jobs/video-job', thumbnail]] as const) {
    await page.route(`**/api/fs${endpoint}/*`, route => {
      expect(route.request().method()).toBe('POST')
      expect(route.request().headers()['x-webfile-worker-scope']).toBe('normal')
      item.paused = route.request().url().endsWith('/pause')
      if (item === thumbnail) thumbnail.state = item.paused ? 'settling' : 'generating'
      item.updated_at = new Date(Date.parse(item.updated_at) + 1000).toISOString()
      return route.fulfill({ json: item })
    })
  }
  await page.goto('/')
  let dialog = await openJobs(page)
  for (const label of ['Refresh folder sizes media', 'Video thumbnail · movie.mp4']) {
    let details = await selectTask(dialog, label)
    await details.getByRole('button', { name: 'Pause', exact: true }).click()
    await expect(details.getByRole('button', { name: 'Cancel', exact: true })).toBeVisible()
    if (label === 'Video thumbnail · movie.mp4') {
      await expect(details.getByRole('button', { name: 'Resume', exact: true })).toBeVisible()
      await page.reload()
      dialog = await openJobs(page)
      details = await selectTask(dialog, label)
    }
    await details.getByRole('button', { name: 'Resume', exact: true }).click()
    await expect(details.getByRole('button', { name: 'Pause', exact: true })).toBeVisible()
  }
})

test('suspends and resumes background workers independently from Jobs', async ({ page }) => {
  const status = { thumbnails: false, folder_sizes: false }
  await page.route('**/api/fs/jobs/managed-sizes', route => route.fulfill({ json: { enabled: true, roots: ['/Files'] } }))
  await page.route(/\/api\/fs\/jobs\/managed-sizes\?path=/, route => route.fulfill({ json: {
    path: '/Files', root: '/Files', size: 1024, status: status.folder_sizes ? 'suspended' : 'up_to_date',
  } }))
  await page.route('**/api/fs/jobs/suspension', route => {
    if (route.request().method() === 'PUT') {
      const change = route.request().postDataJSON() as { worker: keyof typeof status; suspended: boolean }
      status[change.worker] = change.suspended
    }
    return route.fulfill({ json: status })
  })
  await page.goto('/')
  const dialog = await openJobs(page)
  await expect(dialog.getByRole('button', { name: 'Folder sizes', exact: true })).toBeVisible()
  const workers = dialog.getByRole('button', { name: 'Workers', exact: true })
  const change = async (label: string) => {
    await workers.click()
    await page.getByRole('menu', { name: 'Background workers' }).getByRole('menuitem', { name: label, exact: true }).click()
  }
  const thumbnails = dialog.getByText('Background thumbnails suspended', { exact: true })
  const folders = dialog.getByText('Folder-size refresh suspended', { exact: true })
  await change('Suspend background thumbnails')
  await expect(thumbnails).toBeVisible()
  await expect(folders).toHaveCount(0)
  await change('Suspend folder-size refresh')
  await expect(folders).toBeVisible()
  expect(status).toEqual({ thumbnails: true, folder_sizes: true })
  await dialog.getByRole('button', { name: 'Folder sizes', exact: true }).click()
  await dialog.getByRole('button', { name: '/Files', exact: true }).click()
  const detail = dialog.getByRole('article', { name: 'Folder refresh status' })
  await expect(detail.getByText('Automatic refresh is suspended', { exact: true })).toBeVisible()
  await expect(detail.getByText('1 KiB', { exact: true })).toBeVisible()
  await dialog.getByRole('button', { name: 'Jobs', exact: true }).click()
  await page.keyboard.press('Escape')
  await expect(dialog).toBeHidden()
  await openJobs(page)
  await expect(thumbnails).toBeVisible()
  await expect(folders).toBeVisible()
  await change('Resume background thumbnails')
  await expect(thumbnails).toHaveCount(0)
  await expect(folders).toBeVisible()
  await change('Resume folder-size refresh')
  await expect(folders).toHaveCount(0)
  expect(status).toEqual({ thumbnails: false, folder_sizes: false })
})

test('reopening Jobs during a suspension change waits for the write result', async ({ page }) => {
  const release = Promise.withResolvers<void>()
  const writing = Promise.withResolvers<void>()
  let reads = 0
  await page.route('**/api/fs/jobs/suspension', async route => {
    if (route.request().method() === 'PUT') {
      writing.resolve()
      await release.promise
      await route.fulfill({ json: { thumbnails: true, folder_sizes: false } })
      return
    }
    reads++
    await route.fulfill({ json: { thumbnails: false, folder_sizes: false } })
  })
  await page.goto('/')
  const dialog = await openJobs(page)
  const workers = dialog.getByRole('button', { name: 'Workers', exact: true })
  await workers.click()
  await page.getByRole('menuitem', { name: 'Suspend background thumbnails', exact: true }).click()
  await writing.promise
  try {
    await page.keyboard.press('Escape')
    await expect(dialog).toBeHidden()
    await openJobs(page)
  } finally {
    release.resolve()
  }
  await expect(dialog.getByText('Background thumbnails suspended', { exact: true })).toBeVisible()
  expect(reads).toBe(1)
  await workers.click()
  await expect(page.getByRole('menuitem', { name: 'Resume background thumbnails', exact: true })).toBeVisible()
})

test('bulk removal confirms the count and clears matching finished jobs', async ({ page }) => {
  const timestamp = '2026-12-20T00:00:00.123456789Z'
  const scan = (id: string, path: string, state: string) => ({
    id, kind: 'calculate_size', sources: [path], destination: '', state, started_at: timestamp, updated_at: timestamp,
    progress_done: 0, progress_total: 0, cancellable: state === 'running',
  })
  const failure = (id: string, path: string) => ({ id, path, phase: 'probing', error: 'Could not read the video duration.', updated_at: timestamp, occurrences: 1 })
  let operations = [
    scan('match-scan', '/Files/Media/folder', 'failed'),
    scan('interrupted', '/Files/Media/interrupted folder', 'interrupted'),
    scan('active', '/Files/Media/active folder', 'running'),
    scan('queued', '/Files/Media/queued folder', 'queued'),
    scan('completed', '/Files/Media/completed folder', 'completed'),
  ]
  let failures = [failure('match-video', '/Files/Media/video.mp4'), failure('other-video', '/Files/Other/video.mp4')]
  let removals = 0
  await page.route('**/api/fs/dir**', route => route.fulfill({ json: { path: '/Files', entries: [] } }))
  await page.route('**/api/fs/operations', route => route.fulfill({ json: { operations } }))
  await page.route('**/api/fs/thumbnails/jobs', route => route.fulfill({ json: { jobs: [] } }))
  await page.route(/\/api\/fs\/thumbnails\/failures(?:\?.*)?$/, route => {
    const query = new URL(route.request().url()).searchParams.get('search')?.toLowerCase() ?? ''
    return route.fulfill({ json: { failures: failures.filter(item => item.path.toLowerCase().includes(query)) } })
  })
  await page.route('**/api/fs/jobs/remove-history', route => {
    removals++
    expect(route.request().method()).toBe('POST')
    const { jobs } = route.request().postDataJSON()
    expect(jobs).toEqual(removals === 1 ? [
      { kind: 'calculate_size', id: 'match-scan', updated_at: timestamp },
      { kind: 'calculate_size', id: 'interrupted', updated_at: timestamp },
      { kind: 'video_thumbnail', id: 'match-video', updated_at: timestamp },
    ] : [
      { kind: 'calculate_size', id: 'completed', updated_at: timestamp },
    ])
    const removedIDs = new Set(jobs.map((job: { id: string }) => job.id))
    operations = operations.filter(operation => !removedIDs.has(operation.id))
    failures = failures.filter(item => !removedIDs.has(item.id))
    return route.fulfill({ json: { removed: jobs } })
  })

  await page.goto('/')
  const jobs = await openJobs(page)
  const search = jobs.getByRole('searchbox', { name: 'Search tasks and jobs' })
  const status = jobs.getByLabel('Filter by status')
  const sort = jobs.getByLabel('Sort by date')
  await search.fill('/Files/Media/')
  const action = jobs.getByRole('button', { name: 'Actions', exact: true })
  const clear = page.getByRole('menuitem', { name: 'Clear history', exact: true })
  const clearHistory = async () => {
    await action.click()
    await clear.click()
  }
  await expect(action).toBeVisible()
  const filterLayout = () => Promise.all([search, status, sort].map(control => control.evaluate(element => {
    const field = element as HTMLElement
    return [field.offsetLeft, field.offsetTop, field.offsetWidth, field.offsetHeight]
  })))
  const filtersWithAction = await filterLayout()
  await status.selectOption('active')
  await expect(action).toBeVisible()
  expect(await filterLayout()).toEqual(filtersWithAction)
  await action.click()
  await expect(clear).toBeDisabled()
  await page.keyboard.press('Escape')
  await expect(jobs).toBeVisible()
  await status.selectOption('attention')
  const confirmation = page.getByRole('alertdialog', { name: 'Clear matching job history', exact: true })
  await clearHistory()
  await expect(confirmation).toContainText('3 finished jobs matching the current filters')
  await confirmation.getByRole('button', { name: 'Cancel', exact: true }).click()
  await expect(action).toBeFocused()
  expect(removals).toBe(0)

  await clearHistory()
  await confirmation.getByRole('button', { name: 'Remove', exact: true }).click()
  await expect(confirmation).toBeHidden()
  await expect(page.getByText('3 jobs removed from history', { exact: true })).toBeVisible()
  await expect(action).toBeVisible()
  await status.selectOption('completed')
  await expect(taskRow(jobs, 'Calculate size completed folder')).toBeVisible()
  await clearHistory()
  await expect(confirmation).toContainText('1 finished job matching the current filters')
  await confirmation.getByRole('button', { name: 'Remove', exact: true }).click()
  await expect(confirmation).toBeHidden()
  await expect(page.getByText('1 job removed from history', { exact: true })).toBeVisible()
  await search.fill('')
  await status.selectOption('all')
  await expect(taskRow(jobs, '/Files/Other/video.mp4')).toBeVisible()
  await expect(taskRow(jobs, '/Files/Media/video.mp4')).toHaveCount(0)
  await expect(taskRow(jobs, '/Files/Media/folder')).toHaveCount(0)
  await expect(taskRow(jobs, 'Calculate size active folder')).toBeVisible()
  await expect(taskRow(jobs, 'Calculate size queued folder')).toBeVisible()
  await expect(taskRow(jobs, 'Calculate size interrupted folder')).toHaveCount(0)
  await expect(taskRow(jobs, 'Calculate size completed folder')).toHaveCount(0)
})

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

test('thumbnail history loads only on Jobs and clears matches across pages', async ({ page }) => {
  const timestamp = '2026-12-20T00:00:00Z'
  const first = { id: 'first', path: '/Files/Media/first.mp4', updated_at: timestamp, occurrences: 1, phase: 'probing', error: 'Probe failed' }
  const second = { ...first, id: 'second', path: '/Files/Media/second.mp4' }
  let reads = 0
  await page.route('**/api/fs/dir**', route => route.fulfill({ json: { path: '/', entries: [] } }))
  await page.route('**/api/fs/operations', route => route.fulfill({ json: { operations: [] } }))
  await page.route('**/api/fs/thumbnails/jobs', route => route.fulfill({ json: { jobs: [] } }))
  await page.route(/\/api\/fs\/thumbnails\/failures(?:\?.*)?$/, route => {
    reads++
    const cursor = new URL(route.request().url()).searchParams.get('cursor_path')
    return route.fulfill({ json: { failures: [cursor ? second : first], next: cursor ? undefined : first, as_of: timestamp } })
  })
  await page.goto('/')
  const dialog = await openTaskHistory(page)
  await expect(dialog.getByText('No file task history yet.')).toBeVisible()
  expect(reads).toBe(0)
  await dialog.getByRole('button', { name: 'Jobs', exact: true }).click()
  await expect(taskRow(dialog, 'first.mp4')).toBeVisible()
  await expect(taskRow(dialog, 'second.mp4')).toHaveCount(0)
  await dialog.getByRole('button', { name: 'Next', exact: true }).click()
  await expect(taskRow(dialog, 'second.mp4')).toBeVisible()
  await expect(taskRow(dialog, 'first.mp4')).toHaveCount(0)
  const more = dialog.getByRole('button', { name: 'Actions', exact: true })
  await more.click()
  await page.getByRole('menuitem', { name: 'Clear history', exact: true }).click()
  const confirm = page.getByRole('alertdialog', { name: 'Clear matching job history' })
  await expect(confirm).toContainText('Remove 2 finished jobs')
  await confirm.getByRole('button', { name: 'Cancel', exact: true }).click()
  await expect(more).toBeFocused()
  await expect(taskRow(dialog, 'second.mp4')).toBeVisible()
})

test('history shows partial scan, discovery, and file-task reasons after reopening', async ({ page }) => {
  const timestamp = '2026-12-20T00:00:00Z'
  const partial = {
    id: 'partial', kind: 'calculate_size', sources: ['/Files/Media'], state: 'completed', started_at: timestamp, updated_at: timestamp,
    message: '8 B · some items could not be accessed',
    diagnostics: [{ phase: 'scanning', detail: 'Could not read 1 entry.\n"blocked": permission denied.', warning: true }],
  }
  const copy = {
    id: 'copy', kind: 'copy', sources: ['/Files/movie.mp4'], state: 'failed', started_at: timestamp, updated_at: timestamp,
    error: 'There is not enough free disk space to complete the operation.',
    diagnostics: [{ phase: 'copying', detail: 'Could not write the file: no space left on device.' }],
  }
  const discovery = {
    id: 'scan', path: '/Files', phase: 'discovering', error: 'Video thumbnail discovery could not check every item.',
    diagnostic: 'Could not check 1 entry.\n"/Files/blocked": permission denied.', updated_at: timestamp, occurrences: 1,
  }
  await page.route('**/api/fs/dir**', route => route.fulfill({ json: { path: '/', entries: [] } }))
  await page.route('**/api/fs/operations', route => route.fulfill({ json: { operations: [partial, copy] } }))
  await page.route('**/api/fs/thumbnails/jobs', route => route.fulfill({ json: { jobs: [] } }))
  await page.route(/\/api\/fs\/thumbnails\/failures(?:\?.*)?$/, route => route.fulfill({ json: { failures: [discovery] } }))
  await page.goto('/')
  const jobs = await openJobs(page)
  let jobDetails = await selectTask(jobs, 'Calculate size Media')
  await expect(jobDetails.locator('pre')).toBeHidden()
  await jobDetails.getByText('Technical details', { exact: true }).click()
  await expect(jobDetails.locator('pre')).toContainText('"blocked": permission denied.')
  jobDetails = await selectTask(jobs, 'Thumbnail discovery · Files')
  await jobDetails.getByText('Technical details', { exact: true }).click()
  await expect(jobDetails.locator('pre')).toContainText('"/Files/blocked": permission denied.')
  await page.reload()
  await openJobs(page)
  await expect(jobs.getByRole('article')).toContainText(discovery.error)
  await expect(jobs.getByRole('article').locator('pre')).toBeHidden()
  await jobs.getByRole('button', { name: 'Task history', exact: true }).click()
  const details = await selectTask(jobs, 'Copy movie.mp4')
  await expect(details).toContainText('Failure details · copying')
  await expect(details).toContainText('Could not write the file: no space left on device.')
})

test('thumbnail jobs reconcile a lost terminal event while the modal stays open', async ({ page }) => {
  await page.clock.install()
  let finished = false
  await page.route('**/api/fs/dir**', route => route.fulfill({ json: { path: '/Files', entries: [], single_root_path: '/Files' } }))
  await page.route('**/api/fs/thumbnails/jobs', route => route.fulfill({ json: { jobs: finished ? [] : [queued] } }))
  await page.goto('/')
  const jobs = await openJobs(page)
  await expect(taskRow(jobs, 'Video thumbnail · movie.mp4')).toBeVisible()
  finished = true
  await page.clock.fastForward(5_000)
  await expect(taskRow(jobs, 'Video thumbnail · movie.mp4')).toHaveCount(0, { timeout: 10000 })
})

test('Jobs groups failed videos under their scan and offers file recovery', async ({ page }) => {
  await page.setViewportSize({ width: 1280, height: 760 })
  const folder = await featureFixture(page, 'job-recovery')
  const path = `${folder.path}/broken.mp4`
  await folder.write(path, 'test video')
  const scan = { id: 'failed-scan', kind: 'generate_thumbnails', sources: [folder.path], state: 'failed',
    updated_at: '2026-12-20T10:00:00Z', error: 'One video thumbnail could not be generated.' }
  const failure = { id: 'broken-thumbnail', path, scan_parent: scan.id, phase: 'generating',
    error: 'Could not generate a thumbnail for this video.', diagnostic: 'FFmpeg: invalid data',
    updated_at: scan.updated_at, occurrences: 1 }
  const completed = [31, 32].map((second, index) => ({ id: `size-${index}`, kind: 'calculate_size',
    state: 'completed', sources: [folder.path], message: `${index + 1} KiB`,
    finished_at: `2026-12-20T10:00:${second}Z`, updated_at: `2026-12-20T10:00:${second}Z` }))
  const retry = { ...queued, id: 'retried-thumbnail', path, name: 'broken.mp4', updated_at: new Date().toISOString() }
  let retried = false
  await page.route('**/api/fs/operations', route => route.fulfill({ json: { operations: [scan, ...completed] } }))
  await page.route('**/api/fs/thumbnails/jobs', route => route.fulfill({ json: { jobs: retried ? [retry] : [] } }))
  await page.route(/\/api\/fs\/thumbnails\/failures(?:\?.*)?$/, route => route.fulfill({ json: { failures: [failure] } }))
  await page.route('**/api/fs/jobs/retry-thumbnail', route => {
    expect(route.request().method()).toBe('POST')
    expect(route.request().postDataJSON()).toEqual({ path })
    retried = true
    return route.fulfill({ status: 202, json: retry })
  })
  await page.goto('/')
  const jobs = await openJobs(page)
  const attention = jobs.getByRole('region', { name: 'Needs attention' })
  const recent = jobs.getByRole('region', { name: 'Recent history' })
  const recentRows = recent.getByRole('button')
  const details = jobs.getByRole('article')
  await expect(recentRows).toHaveCount(2)
  expect(await recent.locator('time').evaluateAll(times => times.map(time => time.getAttribute('datetime'))))
    .toEqual(completed.map(job => job.finished_at).reverse())
  await recentRows.first().click()
  await expect(details.getByText('2 KiB', { exact: true })).toBeVisible()
  await recentRows.last().click()
  await expect(details.getByText('1 KiB', { exact: true })).toBeVisible()
  await expect(attention.getByRole('button')).toHaveCount(1)
  await attention.getByText('1 failed video', { exact: true }).click()
  await attention.getByRole('button', { name: /Video thumbnail · broken.mp4/ }).click()
  await expect(details.getByText(failure.error, { exact: true })).toBeVisible()
  await expect(details.locator('pre')).toBeHidden()
  await details.getByText('Technical details', { exact: true }).click()
  await expect(details.locator('pre')).toBeVisible()
  await details.getByRole('button', { name: 'Retry thumbnail', exact: true }).click()
  await expect(details.getByRole('button', { name: 'Retry in progress' })).toBeDisabled()
  await expect(jobs.getByRole('region', { name: 'Active jobs' })).toContainText('broken.mp4')
  await expect(jobs.getByRole('region', { name: 'Job results' }).getByRole('heading'))
    .toHaveText(['Needs attention 1', 'Active jobs 1', 'Recent history 2'])
  await details.getByRole('button', { name: 'Show in folder', exact: true }).click()
  await expect(jobs).toBeHidden()
  await expect(page.locator('[data-file-entry]').filter({ hasText: 'broken.mp4' })).toBeVisible()
  await expect(page.getByRole('navigation', { name: 'Breadcrumb' }).getByRole('button', { name: folder.path.split('/').at(-1), exact: true })).toBeVisible()
})

test('Jobs shows a live thumbnail failure before and after its history write', async ({ page }) => {
  let socket: WebSocketRoute | undefined
  const timestamp = '2026-12-20T00:00:00.000000001Z'
  const diagnostic = "FFmpeg: exit status 1\nUnknown encoder 'libwebp'"
  const failure = { ...queued, state: 'failed', cancellable: false, updated_at: timestamp, failure_phase: 'generating',
    error: 'FFmpeg could not generate a thumbnail from this video.', diagnostic }
  let historyReady = false
  let historyReads = 0
  await page.routeWebSocket('**/api/fs/ws', ws => { socket = ws })
  await page.route('**/api/fs/dir**', route => route.fulfill({ json: { path: '/', entries: [] } }))
  await page.route('**/api/fs/operations', route => route.fulfill({ json: { operations: [] } }))
  await page.route('**/api/fs/thumbnails/jobs', route => route.fulfill({ json: { jobs: [] } }))
  await page.route(/\/api\/fs\/thumbnails\/failures(?:\?.*)?$/, route => {
    historyReads++
    return route.fulfill({ json: { failures: historyReady ? [{
      id: failure.id, path: failure.path, phase: 'generating', error: failure.error, diagnostic, updated_at: timestamp, occurrences: 1,
    }] : [] } })
  })
  await page.route('**/api/fs/thumbnails/failures/video-job?**', route => {
    historyReady = false
    return route.fulfill({ status: 204 })
  })
  await page.goto('/')
  await expect.poll(() => !!socket).toBe(true)
  const jobs = await openJobs(page)
  await expect.poll(() => historyReads).toBe(1)
  socket!.send(JSON.stringify({ type: 'thumbnail-job-updated', thumbnail_job: { ...failure, failure_history: 'pending' } }))
  const row = taskRow(jobs, 'Video thumbnail · movie.mp4')
  await expect(row).toBeVisible()
  const details = await selectTask(jobs, 'Video thumbnail · movie.mp4')
  await expect(details).toContainText(failure.error)
  await expect(details.locator('pre')).toHaveText(diagnostic)
  await expect.poll(() => historyReads).toBeGreaterThan(1)
  await expect(row).toBeVisible()
  await expect(details.getByRole('button', { name: 'Dismiss' })).toHaveCount(0)

  historyReady = true
  socket!.send(JSON.stringify({ type: 'thumbnail-job-updated', thumbnail_job: { ...failure, failure_history: 'stored' } }))
  await expect(details.getByRole('button', { name: 'Dismiss' })).toBeVisible()
  await expect(details.locator('pre')).toHaveText(diagnostic)
  await expect(row).toHaveCount(1)
  await details.getByRole('button', { name: 'Dismiss' }).click()
  await expect(row).toHaveCount(0)
  const readsBeforeLateUpdate = historyReads
  socket!.send(JSON.stringify({ type: 'thumbnail-job-updated', thumbnail_job: { ...failure, failure_history: 'pending' } }))
  socket!.send(JSON.stringify({ type: 'thumbnail-job-updated', thumbnail_job: {
    ...failure, id: 'marker', name: 'marker.mp4', path: '/Files/marker.mp4', failure_history: 'unavailable',
  } }))
  await expect(taskRow(jobs, 'Video thumbnail · marker.mp4')).toBeVisible()
  await expect(row).toHaveCount(0)

  socket!.send(JSON.stringify({ type: 'thumbnail-job-updated', thumbnail_job: {
    ...failure, id: 'new-variant', updated_at: '2026-12-20T00:00:00.000000002Z', failure_history: 'unavailable',
  } }))
  await expect(row).toHaveCount(1)
  await expect(details).toContainText('Could not save this failure to history.')
  await expect.poll(() => historyReads).toBeGreaterThan(readsBeforeLateUpdate)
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
