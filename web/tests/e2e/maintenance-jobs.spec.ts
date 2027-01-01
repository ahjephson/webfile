import { expect, test, type Locator, type WebSocketRoute } from '@playwright/test'
import { openJobs, selectTask, taskRow } from './task-views'
import { featureFixture } from './feature-fixture'

test('lists the next five folder-size checks from one tracked root in Jobs', async ({ page }) => {
  const root = '/Files/Media'
  const folders = ['Albums', 'Films', 'Music', 'Photos', 'Projects', 'Archive'].map(folder => `${root}/${folder}`)
  const now = Date.now()
  const checks = folders.map((path, index) => ({ path, due_at: new Date(now + (index - 1) * 60_000).toISOString() }))
  let schedule = checks.slice(0, 5)
  let socket: WebSocketRoute | undefined
  await page.setViewportSize({ width: 360, height: 640 })
  await page.routeWebSocket('**/api/fs/ws', route => { socket = route })
  await page.route('**/api/fs/operations', route => route.fulfill({ json: { operations: [] } }))
  await page.route('**/api/fs/jobs/managed-sizes', route => route.fulfill({ json: { enabled: true, roots: [root] } }))
  await page.route('**/api/fs/jobs/managed-sizes/schedule', route => route.fulfill({ json: schedule }))
  await page.goto('/')
  const dialog = await openJobs(page)
  const upcoming = dialog.getByRole('region', { name: 'Upcoming folder-size checks' })
  const paths = upcoming.getByRole('listitem').locator('[data-task-path]')
  await expect(paths).toHaveText(folders.slice(0, 5))
  await expect(upcoming.getByRole('listitem').first()).toContainText('Due now')
  await expect(upcoming.locator('time').last()).toHaveAttribute('datetime', checks[4].due_at)
  await expect(taskRow(dialog, 'Refresh folder sizes Media')).toHaveCount(0)

  await expect.poll(() => !!socket).toBe(true)
  schedule = checks.slice(1)
  const timestamp = new Date().toISOString()
  socket!.send(JSON.stringify({ type: 'operation-updated', operation: {
    id: 'refresh-media', kind: 'refresh_folder_sizes', state: 'running', sources: [root], paused: true, cancellable: true,
    folder_check: { folder: folders[0], reason: 'periodic' },
    started_at: timestamp, updated_at: timestamp,
  } }))
  await expect(taskRow(dialog, 'Refresh folder sizes Media')).toBeVisible()
  await expect(paths).toHaveText(folders.slice(1))
  await expect(upcoming.getByText('Job paused', { exact: true })).toHaveCount(5)
  const results = dialog.getByRole('region', { name: 'Job results' })
  await expect(results.getByRole('heading')).toHaveText(['Active jobs 1', 'Upcoming folder-size checks'])
  const details = await selectTask(dialog, 'Refresh folder sizes Media')
  await expect(details.getByRole('button', { name: 'Resume', exact: true })).toBeInViewport({ ratio: 1 })
  await expect(details.getByRole('button', { name: 'Cancel', exact: true })).toBeInViewport({ ratio: 1 })
  await details.getByRole('button', { name: 'Back to results' }).click()
  await expect(upcoming).toBeVisible()
  await dialog.getByRole('button', { name: 'Task history', exact: true }).click()
  await expect(upcoming).toHaveCount(0)
})

test('the three task views share compact rows and a list-first details layout', async ({ page }) => {
  const path = `/Files/Projects/${'long-folder-component-'.repeat(10)}Archive/Clips`
  const at = '2026-12-20T00:00:00Z'
  await page.setViewportSize({ width: 1220, height: 820 })
  await page.route('**/api/fs/operations', route => route.fulfill({ json: { operations: [
    { id: 'delete-clips', kind: 'delete', state: 'completed', phase: 'completed', sources: [path], updated_at: at },
    { id: 'size-clips', kind: 'calculate_size', state: 'completed', phase: 'completed', sources: [path], updated_at: at, message: '2 KiB' },
  ] } }))
  await page.route('**/api/fs/jobs/managed-sizes', route => route.fulfill({ json: { enabled: true, roots: [path] } }))
  await page.route('**/api/fs/jobs/managed-sizes?*', route => route.fulfill({ json: { path, root: path, status: 'up_to_date', size: 2048 } }))
  await page.route('**/api/fs/jobs/managed-sizes/schedule', route => route.fulfill({ json: [] }))
  await page.goto('/')

  const dialog = await openJobs(page)
  const selections = [
    { tab: 'Task history', list: 'Task history results', detail: 'Selected task or job', name: /^Delete Clips/ },
    { tab: 'Jobs', list: 'Job results', detail: 'Selected task or job', name: /^Calculate size Clips/ },
    { tab: 'Folder sizes', list: 'Tracked folders', detail: 'Selected folder', name: path },
  ]
  const rowHeights: number[] = []
  async function checkPath(row: Locator) {
    const line = row.locator('[data-task-path]')
    await expect(line).toHaveText(path)
    await expect(line).toHaveAttribute('title', path)
    await expect(line).toHaveCSS('white-space', 'nowrap')
    await expect(line).toHaveCSS('text-overflow', 'ellipsis')
    await expect.poll(() => line.evaluate(element => element.scrollWidth > element.clientWidth)).toBe(true)
  }

  for (const { tab, list, detail, name } of selections) {
    await dialog.getByRole('button', { name: tab, exact: true }).click()
    const results = dialog.getByRole('region', { name: list })
    const details = dialog.getByRole('region', { name: detail })
    const row = results.getByRole('button', { name })
    await checkPath(row)
    rowHeights.push((await row.boundingBox())!.height)
    await row.click()
    await expect(row).toHaveAttribute('aria-current', 'true')
    await expect(details.getByText(path, { exact: true }).first()).toBeVisible()
    const resultsBox = (await results.boundingBox())!
    const detailsBox = (await details.boundingBox())!
    const detailShare = detailsBox.width / (resultsBox.width + detailsBox.width)
    expect(detailShare).toBeGreaterThan(1 / 3)
    expect(detailShare).toBeLessThan(1 / 2)
  }
  expect(Math.max(...rowHeights) - Math.min(...rowHeights)).toBeLessThan(2)

  await page.setViewportSize({ width: 390, height: 720 })
  for (const { tab, list, detail, name } of selections) {
    await dialog.getByRole('button', { name: tab, exact: true }).click()
    const results = dialog.getByRole('region', { name: list })
    const details = dialog.getByRole('region', { name: detail })
    const row = results.getByRole('button', { name })
    await expect(results).toBeHidden()
    await expect(details.getByText(path, { exact: true }).first()).toBeVisible()
    await details.getByRole('button', { name: 'Back to results', exact: true }).click()
    await expect(row).toBeFocused()
    await checkPath(row)
  }
})

test('folder refresh rows keep their status and order between internal batches', async ({ page }) => {
  let socket: WebSocketRoute | undefined
  const photos = {
    id: 'photos', kind: 'refresh_folder_sizes', state: 'running', cancellable: true, sources: ['/Files/photos'],
    started_at: '2026-12-20T00:00:01Z', updated_at: '2026-12-20T00:00:03Z',
    folder_check: { folder: '/Files/photos/2026', reason: 'periodic' },
  }
  const media = {
    id: 'media', kind: 'refresh_folder_sizes', state: 'queued', cancellable: true, sources: ['/Files/media'],
    started_at: '2026-12-20T00:00:02Z', updated_at: '2026-12-20T00:00:02Z',
  }
  await page.setViewportSize({ width: 1180, height: 800 })
  await page.routeWebSocket('**/api/fs/ws', route => { socket = route })
  await page.route('**/api/fs/operations', route => route.fulfill({ json: { operations: [photos, media] } }))
  await page.goto('/')
  const jobs = await openJobs(page)
  const active = jobs.getByRole('region', { name: 'Active jobs' })
  const rows = active.getByRole('button')
  const statuses = rows.locator('[data-task-status]')
  await expect(rows).toHaveText([/Refresh folder sizes media/, /Refresh folder sizes photos/])
  await expect(statuses).toHaveText(['queued', 'running'])
  const details = await selectTask(jobs, 'Refresh folder sizes photos')
  await expect.poll(() => !!socket).toBe(true)
  const update = (operation: Record<string, unknown>) => socket!.send(JSON.stringify({ type: 'operation-updated', operation }))
  update({ ...photos, state: 'queued', maintenance_yielded: true, queue_position: 1, updated_at: '2026-12-20T00:00:04Z', message: '1 directory checked' })
  await expect(details).toContainText('1 directory checked')
  await expect(statuses).toHaveText(['queued', 'running'])
  await expect(details.getByRole('button', { name: 'Pause', exact: true })).toBeVisible()
  await expect(details.getByText('Queue position 1', { exact: true })).toHaveCount(0)
  update({ ...media, state: 'running', updated_at: '2026-12-20T00:00:05Z' })
  await expect(statuses).toHaveText(['running', 'running'])
  update({ ...media, state: 'queued', maintenance_yielded: true, updated_at: '2026-12-20T00:00:06Z' })
  update({ ...photos, updated_at: '2026-12-20T00:00:07Z', folder_check: { folder: '/Files/photos/2027', reason: 'periodic' } })
  await expect(details).toContainText('/Files/photos/2027')
  await expect(rows).toHaveText([/Refresh folder sizes media/, /Refresh folder sizes photos/])
  await expect(statuses).toHaveText(['running', 'running'])
  update({ ...photos, state: 'completed', updated_at: '2026-12-20T00:00:08Z', finished_at: '2026-12-20T00:00:08Z' })
  await expect(active.getByRole('button')).toHaveText([/Refresh folder sizes media/])
  await expect(jobs.getByRole('region', { name: 'Recent history' })).toContainText('Refresh folder sizes photos')
})

test('shows the current managed folder without duplicating the schedule', async ({ page }) => {
  let socket: WebSocketRoute | undefined
  const job = {
    id: 'folder-refresh', kind: 'refresh_folder_sizes', state: 'running', cancellable: true,
    sources: ['/Files/media'], started_at: '2026-12-20T00:00:00Z', updated_at: '2026-12-20T00:00:01Z',
    folder_check: { folder: '/Files/media/Films', reason: 'restart' },
    upcoming_folder_checks: ['/Files/media/TV', '/Files/media/Music', '/Files/media/Photos', '/Files/media/Archive', '/Files/media/Podcasts'],
  }
  await page.setViewportSize({ width: 360, height: 720 })
  await page.routeWebSocket('**/api/fs/ws', route => { socket = route })
  await page.route('**/api/fs/operations', route => route.fulfill({ json: { operations: [job] } }))
  await page.goto('/')
  const dialog = await openJobs(page)
  const details = await selectTask(dialog, 'Refresh folder sizes media')
  await expect(details.getByText('Managed root', { exact: true })).toBeVisible()
  await expect(details.getByText('/Files/media', { exact: true })).toBeVisible()
  await expect(details.getByText('Current folder', { exact: true })).toBeVisible()
  await expect(details.getByText('/Files/media/Films', { exact: true })).toBeVisible()
  await expect(details.getByText('Resuming after restart', { exact: true })).toBeVisible()
  const upcoming = details.getByRole('region', { name: 'Up next' })
  await expect(upcoming).toHaveCount(0)
  await expect.poll(() => !!socket).toBe(true)
  socket!.send(JSON.stringify({ type: 'operation-updated', operation: {
    ...job, updated_at: '2026-12-20T00:00:02Z',
    folder_check: { folder: '/Files/media/TV', reason: 'change', changed: '/Files/media/TV/episode.mkv' },
    upcoming_folder_checks: [...job.upcoming_folder_checks.slice(1), '/Files/media/Audiobooks'],
  } }))
  await expect(details.getByText('/Files/media/Films', { exact: true })).toHaveCount(0)
  await expect(details.getByText('/Files/media/TV', { exact: true })).toBeVisible()
  await expect(details.getByText('Change detected', { exact: true })).toBeVisible()
  await expect(details.getByText('/Files/media/TV/episode.mkv', { exact: true })).toBeVisible()
  await expect(upcoming).toHaveCount(0)
  socket!.send(JSON.stringify({ type: 'operation-updated', operation: {
    ...job, state: 'completed', updated_at: '2026-12-20T00:00:03Z', finished_at: '2026-12-20T00:00:03Z',
    folder_check: { folder: '/Files/media/Audiobooks', reason: 'periodic' }, upcoming_folder_checks: undefined,
  } }))
  await expect(details.getByText('Last folder', { exact: true })).toBeVisible()
  await expect(upcoming).toHaveCount(0)
})

test('aligns Actions on Jobs and Task history and hides it on Folder sizes', async ({ page }) => {
  await page.setViewportSize({ width: 360, height: 720 })
  await page.route('**/api/fs/jobs/managed-sizes', route => route.fulfill({ json: { enabled: true, roots: ['/Files/media'] } }))
  await page.goto('/')
  const dialog = await openJobs(page)
  await expect(dialog.getByRole('searchbox', { name: 'Search tasks and jobs' })).toBeFocused()
  const actions = dialog.getByRole('button', { name: 'Actions', exact: true })
  const menu = page.getByRole('menu', { name: 'Actions', exact: true })
  const folderSizes = dialog.getByRole('button', { name: 'Folder sizes', exact: true })
  await expect(folderSizes).toBeVisible()

  await actions.click()
  const position = await actions.boundingBox()
  expect(position).not.toBeNull()
  await expect(page.getByRole('menuitem', { name: 'Generate video thumbnails…', exact: true })).toBeVisible()
  await expect(page.getByRole('menuitem', { name: 'Clear history', exact: true })).toBeVisible()
  await expect(menu).toBeFocused()
  await page.keyboard.press('Escape')
  await expect(menu).toBeHidden()

  await dialog.getByRole('button', { name: 'Task history', exact: true }).click()
  expect(await actions.boundingBox()).toEqual(position)
  await actions.click()
  await expect(page.getByRole('menuitem', { name: 'Clear task history', exact: true })).toBeVisible()
  await expect(menu).toBeFocused()
  await page.keyboard.press('Escape')
  await expect(menu).toBeHidden()

  await folderSizes.click()
  await expect(folderSizes).toHaveAttribute('aria-pressed', 'true')
  await expect(actions).toBeHidden()
  await expect(dialog.getByRole('region', { name: 'Managed folder sizes' })).toBeVisible()

  await dialog.getByRole('button', { name: 'Jobs', exact: true }).click()
  expect(await actions.boundingBox()).toEqual(position)
})

test('queues a recursive thumbnail scan from the Jobs folder picker', async ({ page }) => {
  const folder = await featureFixture(page, 'thumbnail-scan')
  const child = `${folder.path}/media`
  await folder.mkdir(child)
  await page.goto(`/#path=${encodeURIComponent(folder.path)}`)
  await expect(page.getByText('media', { exact: true })).toBeVisible()
  let submitted = ''
  await page.route('**/api/fs/jobs/thumbnail-scan', route => {
    submitted = route.request().postDataJSON().path
    const timestamp = new Date().toISOString()
    return route.fulfill({ status: 202, json: {
      id: 'scoped-thumbnail-scan', kind: 'generate_thumbnails', sources: [submitted], state: 'running',
      started_at: timestamp, updated_at: timestamp, cancellable: true, message: 'Looking for videos',
    } })
  })
  const jobs = await openJobs(page)
  await expect(jobs.getByRole('searchbox', { name: 'Search tasks and jobs' })).toBeFocused()
  const actions = jobs.getByRole('button', { name: 'Actions', exact: true })
  const generate = page.getByRole('menuitem', { name: 'Generate video thumbnails…', exact: true })
  await actions.click()
  await generate.click()
  const picker = page.getByRole('dialog', { name: 'Generate video thumbnails', exact: true })
  const cancel = picker.getByRole('button', { name: 'Cancel', exact: true })
  await expect(cancel).toBeFocused()
  await cancel.click()
  await expect(actions).toBeFocused()
  await actions.click()
  await generate.click()
  await picker.getByRole('button', { name: 'media', exact: true }).click()
  await picker.getByRole('button', { name: 'Queue scan' }).click()
  await expect(picker).toBeHidden()
  await expect(taskRow(jobs, 'Generate video thumbnails media')).toBeVisible()
  await expect(jobs.getByRole('article')).toContainText('Looking for videos')
  expect(submitted).toBe(child)
})

test('browses to a managed child and returns to its refresh job', async ({ page }) => {
  await page.setViewportSize({ width: 360, height: 720 })
  const folder = await featureFixture(page, 'managed-lookup')
  const root = `${folder.path}/media`
  const child = `${root}/TV`
  await folder.mkdir(root)
  await folder.mkdir(child)
  await folder.write(`${root}/notes.txt`, 'not a folder')
  const time = new Date().toISOString()
  const job = { id: 'refresh', kind: 'refresh_folder_sizes', sources: [root],
    state: 'running', message: '124 directories updated', updated_at: time, started_at: time, cancellable: true }
  await page.route('**/api/fs/operations', route => route.fulfill({ json: { operations: [job] } }))
  await page.route(/\/api\/fs\/jobs\/managed-sizes(?:\?|$)/, route => {
    const path = new URL(route.request().url()).searchParams.get('path')
    if (path) return route.fulfill({ json: {
      path, root, status: 'attention', size: 2048, calculated_at: time, job_id: 'refresh',
      diagnostic: 'Showing the last complete total.',
      issues: path === child ? [{ path: `${child}/unreadable`, reason: 'Could not open the file or folder: permission denied.' }] : [],
      more_issues: true,
    } })
    return route.fulfill({ json: { enabled: true, roots: [root] } })
  })
  const parent = folder.path.slice(0, folder.path.lastIndexOf('/')) || '/'
  const folderName = folder.path.slice(folder.path.lastIndexOf('/') + 1)
  // The full suite shares this parent with other fixtures. Keep the picker
  // focused on this tree while loading its descendants through the real API.
  await page.route('**/api/fs/dir?*', async route => {
    if (new URL(route.request().url()).searchParams.get('path') !== parent) return route.fallback()
    const response = await route.fetch()
    if (!response.ok()) return route.fulfill({ response })
    const listing = await response.json()
    return route.fulfill({ response, json: {
      ...listing,
      entries: listing.entries.filter((entry: { path: string }) => entry.path === folder.path),
    } })
  })
  await page.goto(`/#path=${encodeURIComponent(parent)}`)
  const jobs = await openJobs(page)
  const folderSizesTab = jobs.getByRole('button', { name: 'Folder sizes', exact: true })
  await folderSizesTab.tap()
  const panel = jobs.getByRole('region', { name: 'Managed folder sizes' })
  await expect(panel.getByRole('switch', { name: 'Automatically refresh folder sizes' })).toHaveCount(0)
  await expect(panel.getByRole('searchbox')).toHaveCount(0)
  const browse = panel.getByRole('button', { name: 'Browse folders', exact: true })
  await browse.tap()
  const picker = page.getByRole('dialog', { name: 'Look up folder size', exact: true })
  await expect(picker.getByRole('button', { name: 'New folder' })).toHaveCount(0)
  await picker.getByRole('button', { name: 'Cancel', exact: true }).tap()
  await expect(browse).toBeFocused()
  await browse.tap()
  await picker.getByRole('button', { name: folderName, exact: true }).tap()
  await picker.getByRole('button', { name: 'media', exact: true }).tap()
  const childFolder = picker.getByRole('button', { name: 'TV', exact: true })
  await expect(childFolder).toBeVisible()
  await expect(picker.getByText('notes.txt', { exact: true })).toHaveCount(0)
  await childFolder.tap()
  await picker.getByRole('button', { name: 'Look up', exact: true }).tap()
  await expect(picker).toBeHidden()
  const status = panel.getByRole('article', { name: 'Folder refresh status' })
  await expect(panel.getByRole('heading', { name: child, exact: true })).toBeVisible()
  await expect(panel.getByRole('region', { name: 'Tracked folders' })).toBeHidden()
  await expect(status).toContainText('Needs attention', { timeout: 3000 })
  await expect(status).toContainText('2 KiB')
  const issues = status.getByRole('region', { name: 'Entries that could not be included' })
  await expect(issues).toContainText(`${child}/unreadable`)
  await expect(issues).toContainText('permission denied')
  await expect(issues).toContainText('More entries were omitted')
  await jobs.getByRole('button', { name: 'Close', exact: true }).click()
  await openJobs(page)
  const search = jobs.getByRole('searchbox', { name: 'Search tasks and jobs' })
  await search.fill('another folder')
  await jobs.getByLabel('Filter by status').selectOption('completed')
  await folderSizesTab.click()
  await expect(panel.getByRole('heading', { name: child, exact: true })).toBeVisible()
  await status.getByRole('button', { name: 'View size job' }).click()
  await expect(jobs.getByRole('article')).toContainText('124 directories updated')
  await jobs.getByRole('button', { name: 'Back to results' }).click()
  await expect(search).toHaveValue('another folder')
  await expect(jobs.getByLabel('Filter by status')).toHaveValue('completed')
  await folderSizesTab.click()
  await panel.getByRole('button', { name: 'Back to results' }).click()
  await expect(panel.getByRole('region', { name: 'Tracked folders' })).toBeVisible()
  await expect(browse).toBeFocused()
  await panel.getByRole('button', { name: root, exact: true }).click()
  await expect(panel.getByRole('button', { name: 'Stop refreshing' })).toBeVisible()
  await expect(status).toContainText('Entries were omitted. Calculate the size again')
})

test('automatic folder size refresh is saved from Settings only', async ({ page }) => {
  let enabled = false
  const changes: boolean[] = []
  await page.route('**/api/fs/jobs/managed-sizes', route => {
    if (route.request().method() === 'PUT') {
      enabled = route.request().postDataJSON().enabled
      changes.push(enabled)
    }
    return route.fulfill({ json: { enabled, roots: ['/Files/media'] } })
  })
  await page.goto('/')
  const settingsButton = page.getByRole('button', { name: 'Settings', exact: true })
  const dialog = page.getByRole('dialog', { name: 'Settings', exact: true })
  const toggle = dialog.getByRole('switch', { name: 'Automatically refresh folder sizes', exact: true })
  const jobs = page.getByRole('dialog', { name: 'Tasks', exact: true })
  const folderSizes = jobs.getByRole('button', { name: 'Folder sizes', exact: true })
  const closeJobs = () => jobs.getByRole('button', { name: 'Close', exact: true }).click()
  async function showJobsWithSettingLoaded() {
    const loaded = page.waitForResponse(response => response.url().endsWith('/api/fs/jobs/managed-sizes') && response.request().method() === 'GET')
    await openJobs(page)
    await loaded
  }

  await settingsButton.click()
  await expect(toggle).toBeEnabled()
  await toggle.check()
  expect(changes).toEqual([])
  await dialog.getByRole('button', { name: 'Cancel', exact: true }).click()
  await expect(dialog).toBeHidden()
  await showJobsWithSettingLoaded()
  await expect(folderSizes).toHaveCount(0)
  await closeJobs()

  await settingsButton.click()
  await expect(toggle).toBeEnabled()
  await expect(toggle).not.toBeChecked()
  await toggle.check()
  await dialog.getByRole('button', { name: 'Save settings', exact: true }).click()
  await expect(dialog).toBeHidden()
  expect(changes).toEqual([true])

  await showJobsWithSettingLoaded()
  await folderSizes.click()
  await expect(jobs.getByRole('button', { name: '/Files/media', exact: true })).toBeVisible()
  await expect(jobs.getByRole('switch', { name: 'Automatically refresh folder sizes' })).toHaveCount(0)
  await closeJobs()
  await settingsButton.click()
  await expect(toggle).toBeChecked()
  await toggle.uncheck()
  await dialog.getByRole('button', { name: 'Save settings', exact: true }).click()
  await expect(dialog).toBeHidden()
  await showJobsWithSettingLoaded()
  await expect(folderSizes).toHaveCount(0)
  await expect(jobs.getByRole('region', { name: 'Job results' })).toBeVisible()
  await closeJobs()

  await settingsButton.click()
  await expect(toggle).toBeEnabled()
  await expect(toggle).not.toBeChecked()
  await toggle.check()
  await dialog.getByRole('button', { name: 'Save settings', exact: true }).click()
  await expect(dialog).toBeHidden()
  await showJobsWithSettingLoaded()
  await folderSizes.click()
  await expect(jobs.getByRole('button', { name: '/Files/media', exact: true })).toBeVisible()
  expect(changes).toEqual([true, false, true])
})

test('managed sizes show warnings only when they need attention', async ({ page }) => {
  const entry = (name: string, managed: boolean, attention = false) => ({
    name, path: `/Files/${name}`, is_dir: true, can_navigate: true, size: 4096,
    size_status: 'ready', size_stale_reason: 'restored', size_managed: managed, size_needs_attention: attention,
    modified: new Date().toISOString(), mode: 'drwx------',
  })
  await page.route('**/api/fs/dir**', route => route.fulfill({ json: {
    path: '/Files', entries: [entry('managed', true), entry('manual', false), entry('blocked', true, true)],
  } }))
  await page.goto('/#path=%2FFiles')
  const managed = page.locator('[data-drop-directory="/Files/managed"]')
  const manual = page.locator('[data-drop-directory="/Files/manual"]')
  const blocked = page.locator('[data-drop-directory="/Files/blocked"]')
  await expect(managed).toContainText(/4(?:\.00)? KiB/)
  await expect(managed.getByLabel(/Restored from before WebFile restarted/)).toHaveCount(0)
  await expect(manual.getByLabel(/Restored from before WebFile restarted/)).toBeVisible()
  await expect(blocked.getByLabel(/Automatic size refresh needs attention/)).toBeVisible()
})

test('Settings reloads the refresh toggle after elevation expires and preserves other edits', async ({ page }) => {
  const now = Date.now()
  const expiresAt = new Date(now + 60_000).toISOString()
  let elevated = true
  const writes: string[] = []
  await page.clock.install({ time: now })
  await page.route('**/api/session', route => route.fulfill({ json: {
    authenticated: true, mode: 'pam', user: { username: 'alex' }, elevated, elevation_available: true,
    elevation_expires_at: elevated ? expiresAt : undefined,
  } }))
  await page.route('**/api/fs/jobs/managed-sizes', route => {
    const scope = route.request().headers()['x-webfile-worker-scope']
    if (route.request().method() === 'PUT') writes.push(scope)
    if (scope !== (elevated ? expiresAt : 'normal')) {
      return route.fulfill({ status: 409, json: { code: 'worker_scope_changed', error: 'The background worker changed.' } })
    }
    return route.fulfill({ json: { enabled: false, roots: [] } })
  })

  await page.goto('/')
  await page.getByRole('button', { name: 'Settings', exact: true }).click()
  const settings = page.getByRole('dialog', { name: 'Settings', exact: true })
  const toggle = settings.getByRole('switch', { name: 'Automatically refresh folder sizes' })
  const wordWrap = settings.getByRole('switch', { name: 'Word wrap by default' })
  await expect(toggle).toBeEnabled()
  await toggle.check()
  const wrapped = await wordWrap.isChecked()
  await wordWrap.setChecked(!wrapped)
  elevated = false
  await page.clock.fastForward(61_000)
  await expect(settings.getByText('The background worker changed. Review the automatic refresh setting again.')).toBeVisible()
  await expect(toggle).toBeEnabled()
  await expect(toggle).not.toBeChecked()
  await expect(wordWrap).toHaveAttribute('aria-checked', String(!wrapped))
  expect(writes).toEqual([])
  await toggle.check()
  await settings.getByRole('button', { name: 'Save settings' }).click()
  await expect(settings).toBeHidden()
  expect(writes).toEqual(['normal'])
})

test('Calculate size history does not consume file-task history slots', async ({ page }) => {
  const timestamp = new Date().toISOString()
  const operation = (id: string, kind: string) => ({
    id, kind, sources: [`/Files/${id}`], state: 'completed', started_at: timestamp, updated_at: timestamp,
  })
  const operations = [
    ...Array.from({ length: 105 }, (_, index) => operation(`calculation-${index}`, 'calculate_size')),
    operation('file-copy.txt', 'copy'),
  ]
  await page.route('**/api/fs/operations', route => route.fulfill({ json: { operations } }))
  await page.goto('/')
  const dialog = await openJobs(page)
  await expect(taskRow(dialog, 'Calculate size calculation-104')).toBeVisible()
  await dialog.getByRole('button', { name: 'Actions', exact: true }).click()
  await page.getByRole('menuitem', { name: 'Clear history', exact: true }).click()
  const confirmation = page.getByRole('alertdialog', { name: 'Clear matching job history' })
  await expect(confirmation).toContainText('105 finished jobs matching the current filters')
  await confirmation.getByRole('button', { name: 'Cancel' }).click()
  await dialog.getByRole('button', { name: 'Task history', exact: true }).click()
  await expect(taskRow(dialog, 'Copy file-copy.txt')).toBeVisible()
})
