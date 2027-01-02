import { expect, test } from '@playwright/test'
import { openJobs, openTaskHistory, selectTask, taskRow } from './task-views'

test('opening a locked folder offers elevation and enters it after reauthentication', async ({ page }) => {
  let elevated = false
  let attempts = 0
  const session = () => ({ authenticated: true, mode: 'pam', user: { username: 'alex' }, elevation_available: true, elevated })
  await page.route('**/api/session', route => route.fulfill({ json: session() }))
  await page.route('**/api/elevation', route => {
    attempts++
    elevated = true
    return route.fulfill({ json: session() })
  })
  await page.route('**/api/fs/dir**', route => {
    const path = new URL(route.request().url()).searchParams.get('path')
    if (path === '/docs/locked' && !elevated) return route.fulfill({ status: 403, json: { error: 'Access denied', code: 'filesystem_permission_denied' } })
    const entry = path === '/docs/locked'
      ? { path: '/docs/locked/recovered.txt', name: 'recovered.txt', is_dir: false, size: 1, mode: '-rw-------' }
      : { path: '/docs/locked', name: 'locked', is_dir: true, can_navigate: elevated, size: 0, mode: 'd---------' }
    return route.fulfill({ json: { path, entries: [{ ...entry, modified: '2000-01-01T00:00:00Z' }] } })
  })

  await page.goto('/#path=%2Fdocs')
  const locked = page.locator('[data-file-entry]').filter({ hasText: 'locked' })
  const dialog = page.getByRole('dialog', { name: 'Elevate access', exact: true })
  await locked.dblclick()
  await expect(dialog.getByText('You need additional access to open “locked”.')).toBeVisible()
  await dialog.getByRole('button', { name: 'Cancel' }).click()
  await expect(dialog).toBeHidden()
  await expect(page).toHaveURL(/#path=%2Fdocs$/)
  expect(attempts).toBe(0)

  await locked.dblclick()
  await dialog.getByLabel('Password for alex').fill('test-password')
  await dialog.getByRole('button', { name: 'Elevate access', exact: true }).click()
  await expect(page.locator('[data-file-entry]').filter({ hasText: 'recovered.txt' })).toBeVisible()
  await expect(page).toHaveURL(/#path=%2Fdocs%2Flocked$/)
  expect(attempts).toBe(1)
})

for (const fromHistory of [false, true]) test(`a partially completed delete resumes after elevation ${fromHistory ? 'from history' : 'from its failure prompt'}`, async ({ page }) => {
  let elevated = false
  let elevationAttempts = 0
  let deleteRequests = 0
  let send: ((message: unknown) => void) | undefined
  const scope = new Date(Date.now() + 5 * 60_000).toISOString()
  const session = () => ({ authenticated: true, mode: 'pam', user: { username: 'alex' }, elevation_available: true, elevated,
    ...(elevated ? { elevation_expires_at: scope } : {}) })
  const running = { id: 'blocked-delete', kind: 'delete', sources: ['/docs/parent'], state: 'running',
    started_at: '2000-01-01T00:00:00Z', updated_at: '2000-01-01T00:00:00Z', cancellable: true }
  const retry = { kind: 'delete', sources: ['/docs/parent'], skip_missing_sources: true }
  const failed = { ...running, state: 'failed', updated_at: '2000-01-01T00:00:01Z', cancellable: false, items_done: 1,
    progress_done: 1, progress_total: 4, progress_unit: 'items', error: 'You do not have permission to access this file or folder.',
    error_code: 'filesystem_permission_denied', elevation_retry: retry }
  let tasks: typeof running[] = []
  await page.route('**/api/session', route => route.fulfill({ json: session() }))
  await page.route('**/api/elevation', route => {
    if (++elevationAttempts === 1) return route.fulfill({ status: 401, json: { error: 'Authentication failed' } })
    elevated = true
    return route.fulfill({ json: session() })
  })
  await page.route('**/api/fs/dir**', route => route.fulfill({ json: { path: '/docs', entries: [
    { name: 'parent', path: '/docs/parent', is_dir: true, can_navigate: true, size: 0, modified: '2000-01-01T00:00:00Z', mode: 'drwxr-xr-x' },
  ] } }))
  await page.route('**/api/fs/operations', route => {
    if (route.request().method() !== 'POST') return route.fulfill({ json: { operations: tasks } })
    deleteRequests++
    if (deleteRequests === 1) {
      expect(route.request().postDataJSON()).toEqual({ kind: 'delete', sources: ['/docs/parent'] })
      tasks = [running]
      return route.fulfill({ status: 202, json: running })
    }
    expect(elevated).toBe(true)
    expect(route.request().headers()['x-webfile-worker-scope']).toBe(scope)
    expect(route.request().postDataJSON()).toEqual(retry)
    const completed = { ...running, id: 'resumed-delete', state: 'completed', elevated: true, message: 'Deleted 3 items' }
    tasks = [failed, completed]
    return route.fulfill({ status: 202, json: completed })
  })
  await page.routeWebSocket('**/api/fs/ws', socket => { send = message => socket.send(JSON.stringify(message)) })
  await page.goto('/#path=%2Fdocs')
  await expect.poll(() => !!send).toBe(true)
  await page.locator('[data-file-entry]').filter({ hasText: 'parent' }).click({ button: 'right' })
  await page.getByRole('menuitem', { name: 'Delete', exact: true }).click()
  const confirmation = page.getByRole('alertdialog', { name: 'Delete', exact: true })
  await confirmation.getByRole('button', { name: 'Delete permanently' }).click()
  await expect(confirmation).toBeHidden()
  tasks = [failed]
  send?.({ type: 'operation-updated', operation: failed })

  const dialog = page.getByRole('dialog', { name: 'Elevate access', exact: true })
  await expect(dialog.getByText(/Some items were already deleted/)).toBeVisible()
  const notice = page.locator('.p-toast').getByRole('alert')
  await expect(notice).toContainText('Delete failed')
  if (fromHistory) {
    await dialog.getByRole('button', { name: 'Cancel', exact: true }).click()
    await expect(dialog).toBeHidden()
    expect(deleteRequests).toBe(1)
    const history = await openTaskHistory(page)
    const detail = await selectTask(history, 'Delete parent')
    await expect(detail.getByText(failed.error, { exact: true })).toBeVisible()
    await detail.getByRole('button', { name: 'Elevate and retry…', exact: true }).click()
  }
  await dialog.getByLabel('Password for alex').fill('test-password')
  const submit = dialog.getByRole('button', { name: 'Elevate and retry', exact: true })
  await submit.click()
  await expect(dialog.getByText('Authentication failed')).toBeVisible()
  await expect(notice).toContainText('Delete failed')
  expect(deleteRequests).toBe(1)
  if (fromHistory) {
    send?.({ type: 'operation-updated', operation: { ...running, id: 'unrelated-copy', kind: 'copy', state: 'failed', error: 'Disk full' } })
    await expect(notice).toContainText('Copy failed')
  }
  await submit.click()
  await expect(dialog).toBeHidden()
  await expect(notice).toContainText('Delete complete')
  await expect(notice).not.toContainText('Delete failed')
  if (fromHistory) {
    await expect(notice).toContainText('Copy failed. Disk full')
    await expect(notice).toHaveClass(/p-toast-message-error/)
  } else {
    await expect(notice).toHaveClass(/p-toast-message-success/)
  }
  const history = fromHistory ? page.getByRole('dialog', { name: 'Tasks', exact: true }) : await openTaskHistory(page)
  await expect(history.getByRole('button', { name: /Delete parent completed Elevated/ })).toBeVisible()
  expect(elevated).toBe(true)
  expect(deleteRequests).toBe(2)
})
test('elevation retries a denied new folder with the original name', async ({ page }) => {
  let elevated = false
  let created = false
  const scope = new Date(Date.now() + 5 * 60_000).toISOString()
  const session = () => ({ authenticated: true, mode: 'pam', user: { username: 'alex' }, elevation_available: true, elevated,
    ...(elevated ? { elevation_expires_at: scope } : {}) })
  await page.route('**/api/session', route => route.fulfill({ json: session() }))
  await page.route('**/api/elevation', route => {
    elevated = true
    return route.fulfill({ json: session() })
  })
  await page.route('**/api/fs/dir**', route => route.fulfill({ json: { path: '/docs', entries: created ? [
    { name: 'original', path: '/docs/original', is_dir: true, size: 0, modified: '2000-01-01T00:00:00Z', mode: 'drwxr-xr-x' },
  ] : [] } }))
  await page.route('**/api/fs/mkdir', route => {
    expect(route.request().postDataJSON()).toEqual({ path: '/docs/original' })
    if (!elevated) return route.fulfill({ status: 403, json: { error: 'Access denied', code: 'filesystem_permission_denied' } })
    expect(route.request().headers()['x-webfile-worker-scope']).toBe(scope)
    created = true
    return route.fulfill({ json: { ok: true } })
  })

  await page.goto('/#path=%2Fdocs')
  await page.getByRole('button', { name: 'New folder', exact: true }).click()
  const folder = page.getByRole('dialog', { name: 'New folder', exact: true })
  await folder.getByLabel('Folder name').fill('original')
  await folder.getByRole('button', { name: 'Create', exact: true }).click()
  const dialog = page.getByRole('dialog', { name: 'Elevate access', exact: true })
  await dialog.getByLabel('Password for alex').fill('test-password')
  await dialog.getByRole('button', { name: 'Elevate and retry', exact: true }).click()
  await expect(folder).toBeHidden()
  await expect(page.locator('[data-file-entry]').filter({ hasText: 'original' })).toBeVisible()
})

test('prompts for elevation, reports a failed drop, and lets it be retried', async ({ page }) => {
  let elevated = false
  let dropAttempts = 0
  let submittedPassword = ''
  const expiresAt = new Date(Date.now() + 5 * 60_000).toISOString()
  const session = () => ({
    authenticated: true,
    mode: 'pam',
    user: { username: 'alex', uid: 1000, gid: 1000, home: '/home/alex' },
    csrf_token: 'test-csrf',
    elevation_available: true,
    elevated,
    ...(elevated ? { elevation_expires_at: expiresAt } : {}),
  })

  await page.route('**/api/session', route => route.fulfill({ json: session() }))
  await page.route('**/api/fs/operations', route => route.fulfill({ json: { operations: [] } }))
  await page.route('**/api/elevation', async route => {
    if (route.request().method() === 'POST') {
      submittedPassword = (route.request().postDataJSON() as { password: string }).password
      elevated = true
      await route.fulfill({ json: session() })
      return
    }
    if (++dropAttempts === 1) {
      await route.fulfill({ status: 502, json: { error: 'Could not stop elevated work. Try dropping elevated access again.' } })
      return
    }
    elevated = false
    await route.fulfill({ status: 204 })
  })
  await page.route('**/api/fs/dir**', route => route.fulfill({
    json: {
      path: '/',
      entries: [{
        name: 'restricted',
        path: '/restricted',
        is_dir: true,
        can_navigate: elevated,
        size: 0,
        modified: '2000-01-01T00:00:00Z',
        mode: 'd---------',
      }],
    },
  }))

  await page.goto('/')
  await page.getByRole('button', { name: 'Elevate access' }).click()
  const dialog = page.getByRole('dialog', { name: 'Elevate access' })
  await expect(dialog.getByText('Temporarily run file operations with root permissions.')).toBeVisible()
  await dialog.locator('input[type="password"]').fill('correct horse battery staple')
  await dialog.getByRole('button', { name: 'Elevate access' }).click()

  expect(submittedPassword).toBe('correct horse battery staple')
  await expect(page.getByRole('button', { name: 'Drop elevated access' })).toBeVisible()
  await expect(page.getByText(/Elevated until/)).toBeVisible()

  await page.getByRole('button', { name: 'Drop elevated access' }).click()
  const confirmation = page.getByRole('alertdialog', { name: 'Remove elevated access?' })
  await expect(confirmation).toBeVisible()
  await expect(confirmation.getByRole('checkbox')).toHaveCount(0)
  await expect(confirmation.getByRole('button', { name: 'Remove elevation' })).toBeEnabled()
  expect(elevated).toBe(true)
  await confirmation.getByRole('button', { name: 'Cancel', exact: true }).click()
  await expect(confirmation).toBeHidden()
  expect(elevated).toBe(true)
  await page.getByRole('button', { name: 'Drop elevated access' }).click()
  await confirmation.getByRole('button', { name: 'Remove elevation', exact: true }).click()
  await expect(page.getByText('Could not stop elevated work. Try dropping elevated access again.')).toBeVisible()
  await page.getByRole('button', { name: 'Drop elevated access' }).click()
  await confirmation.getByRole('button', { name: 'Remove elevation', exact: true }).click()
  await expect(page.getByRole('button', { name: 'Elevate access' })).toBeVisible()
})

test('requires acknowledgement before dropping access that would stop a running task', async ({ page }) => {
  let elevated = true
  let running = false
  let dropAttempts = 0
  const expiresAt = new Date(Date.now() + 5 * 60_000).toISOString()
  await page.route('**/api/session', route => route.fulfill({ json: {
    authenticated: true, mode: 'pam', user: { username: 'alex' }, elevation_available: true, elevated,
    ...(elevated ? { elevation_expires_at: expiresAt } : {}),
  } }))
  await page.route('**/api/elevation', route => {
    dropAttempts++
    elevated = false
    return route.fulfill({ status: 204 })
  })
  await page.route('**/api/fs/dir**', route => route.fulfill({ json: { path: '/', entries: [] } }))
  await page.route('**/api/fs/operations', route => route.fulfill({ json: {
    operations: [{
      id: 'elevated-copy', kind: 'copy', sources: ['/source.txt'], destination: '/destination',
      state: running ? 'running' : 'queued', cancellable: true,
      started_at: '2026-01-01T00:00:00Z', updated_at: '2026-01-01T00:00:00Z',
    }],
  } }))

  await page.goto('/')
  const drop = page.getByRole('button', { name: 'Drop elevated access', exact: true })
  const dialog = page.getByRole('alertdialog', { name: 'Remove elevated access?' })
  const acknowledgement = dialog.getByRole('checkbox', { name: /I understand/ })
  const remove = dialog.getByRole('button', { name: 'Remove elevation' })
  await drop.click()
  await expect(remove).toBeEnabled()
  await expect(acknowledgement).toHaveCount(0)

  // Work starting after the dialog opened must still require acknowledgement.
  running = true
  await remove.click()
  await expect(acknowledgement).toBeVisible()
  await expect(remove).toBeDisabled()
  expect(dropAttempts).toBe(0)

  await acknowledgement.check()
  await dialog.getByRole('button', { name: 'Cancel' }).click()
  await expect(dialog).toBeHidden()
  await drop.click()
  await expect(acknowledgement).not.toBeChecked()
  await expect(remove).toBeDisabled()
  await acknowledgement.check()
  await expect(remove).toBeEnabled()
  await remove.click()
  await expect(page.getByRole('button', { name: 'Elevate access' })).toBeVisible()
  expect(dropAttempts).toBe(1)
})

test('keeps one task view across expiry and warns before stopping a finishing move', async ({ page }) => {
  const now = Date.now()
  const timestamp = new Date(now).toISOString()
  const expiresAt = new Date(now + 60_000).toISOString()
  let elevated = true
  let stopped = false
  let drops = 0
  await page.clock.install({ time: now })
  await page.route('**/api/session', route => route.fulfill({ json: {
    authenticated: true, mode: 'pam', user: { username: 'alex' }, elevation_available: true, elevated,
    ...(elevated ? { elevation_expires_at: expiresAt } : {}),
  } }))
  await page.route('**/api/fs/dir**', route => route.fulfill({ json: { path: '/', entries: [] } }))
  await page.route('**/api/elevation', route => {
    drops++
    stopped = true
    return route.fulfill({ status: 204 })
  })
  await page.route('**/api/fs/operations', route => route.fulfill({ json: {
    operations: [
      { id: 'normal-active', kind: 'copy', sources: ['/normal-active.txt'], state: 'running', started_at: timestamp, updated_at: timestamp },
      { id: 'normal-finished', kind: 'copy', sources: ['/normal-finished.txt'], state: 'completed', started_at: timestamp, updated_at: timestamp },
      { id: 'elevated-finished', kind: 'copy', sources: ['/elevated-finished.txt'], state: 'completed', started_at: timestamp, updated_at: timestamp, elevated: true, elevation_ended: !elevated },
      { id: 'elevated-active', kind: 'move', sources: ['/elevated-active.txt'], state: stopped ? 'cancelled' : 'running', started_at: timestamp, updated_at: timestamp, cancellable: !stopped, elevated: true, elevation_ended: !elevated },
    ],
    elevated_work_in_progress: !stopped,
  } }))

  await page.goto('/')
  const pane = page.getByRole('complementary', { name: 'Tasks', exact: true })
  await page.getByRole('button', { name: 'Open tasks', exact: true }).click()
  await expect(pane.getByText(/normal-active\.txt/)).toBeVisible()
  await expect(pane.getByText(/elevated-active\.txt/)).toBeVisible()
  await expect(pane.getByText('Elevated', { exact: true })).toBeVisible()

  const history = await openTaskHistory(page)
  await expect(taskRow(history, 'normal-finished.txt')).toBeVisible()
  const elevatedHistory = taskRow(history, 'elevated-finished.txt')
  await expect(elevatedHistory.getByText('Elevated', { exact: true })).toBeVisible()
  await elevatedHistory.click()
  await expect(history.getByRole('article').getByText('/elevated-finished.txt', { exact: true })).toBeVisible()

  elevated = false
  await page.clock.fastForward(61_000)
  await expect(history).toBeVisible()
  await expect(history.getByRole('article').getByText('/elevated-finished.txt', { exact: true })).toBeVisible()
  await expect(page.getByText('Stop elevated work', { exact: true })).toBeVisible()
  await page.keyboard.press('Escape')
  await expect(history).toBeHidden()
  if (!await pane.isVisible()) await page.getByRole('button', { name: 'Open tasks', exact: true }).click()
  await expect(pane.getByText('Finishing after elevated access expired')).toBeVisible()
  await pane.getByRole('button', { name: 'Close', exact: true }).click()

  await page.getByRole('button', { name: 'Drop elevated access', exact: true }).click()
  const confirmation = page.getByRole('alertdialog', { name: 'Remove elevated access?' })
  const remove = confirmation.getByRole('button', { name: 'Remove elevation' })
  await expect(remove).toBeDisabled()
  expect(drops).toBe(0)
  await confirmation.getByRole('checkbox').check()
  await remove.click()
  await expect(confirmation).toBeHidden()
  expect(drops).toBe(1)
  await page.getByRole('button', { name: 'Open tasks', exact: true }).click()
  await expect(pane.getByText(/normal-active\.txt/)).toBeVisible()
  await page.clock.fastForward(6_000)
  await expect(pane.getByText(/elevated-active\.txt/)).toHaveCount(0)
})

test('refreshes the open Jobs history when the elevated worker expires', async ({ page }) => {
  const now = Date.now()
  const timestamp = new Date(now).toISOString()
  const expiresAt = new Date(now + 60_000).toISOString()
  let elevated = true
  let removals = 0
  await page.clock.install({ time: now })
  await page.route('**/api/session', route => route.fulfill({ json: {
    authenticated: true, mode: 'pam', user: { username: 'alex' }, elevation_available: true, elevated,
    ...(elevated ? { elevation_expires_at: expiresAt } : {}),
  } }))
  await page.route('**/api/fs/dir**', route => route.fulfill({ json: { path: '/', entries: [] } }))
  await page.route('**/api/fs/operations', route => route.fulfill({ json: { operations: [] } }))
  await page.route('**/api/fs/jobs/remove-history', route => {
    removals++
    return route.fulfill({ json: { removed: [] } })
  })
  await page.route(/\/api\/fs\/thumbnails\/failures(?:\?.*)?$/, route => {
    const worker = elevated ? 'elevated' : 'normal'
    return route.fulfill({ json: { failures: [{ id: worker, path: `/${worker}-clip.mp4`,
      updated_at: timestamp, occurrences: 1, phase: 'probing', error: 'Probe failed' }] } })
  })
  await page.goto('/')
  const dialog = await openTaskHistory(page)
  await dialog.getByRole('button', { name: 'Jobs', exact: true }).click()
  await expect(taskRow(dialog, 'elevated-clip.mp4')).toBeVisible()
  await dialog.getByRole('button', { name: 'Actions' }).click()
  await page.getByRole('menuitem', { name: 'Clear history', exact: true }).click()
  const clear = page.getByRole('alertdialog', { name: 'Clear matching job history' })
  await expect(clear).toBeVisible()

  elevated = false
  await page.clock.fastForward(61_000)
  await expect(taskRow(dialog, 'normal-clip.mp4')).toBeVisible()
  await expect(taskRow(dialog, 'elevated-clip.mp4')).toHaveCount(0)
  await clear.getByRole('button', { name: 'Remove', exact: true }).click()
  await expect(clear).toBeHidden()
  expect(removals).toBe(0)
  await expect(taskRow(dialog, 'normal-clip.mp4')).toBeVisible()
})

test('asks for acknowledgement when work starts after the idle check', async ({ page }) => {
  const expiresAt = new Date(Date.now() + 60_000).toISOString()
  let elevated = true
  let stops = 0
  await page.route('**/api/session', route => route.fulfill({ json: {
    authenticated: true, mode: 'pam', user: { username: 'alex' }, elevation_available: true, elevated,
    ...(elevated ? { elevation_expires_at: expiresAt } : {}),
  } }))
  await page.route('**/api/fs/dir**', route => route.fulfill({ json: { path: '/', entries: [] } }))
  await page.route('**/api/fs/operations', route => route.fulfill({ json: { operations: [] } }))
  await page.route('**/api/elevation', route => {
    if (route.request().headers()['x-webfile-elevation-idle-only'] === '1') {
      return route.fulfill({ status: 409, json: { code: 'elevated_work_running', error: 'Elevated work is still in progress.' } })
    }
    stops++
    elevated = false
    return route.fulfill({ status: 204 })
  })
  await page.goto('/')
  await page.getByRole('button', { name: 'Drop elevated access', exact: true }).click()
  const confirm = page.getByRole('alertdialog', { name: 'Remove elevated access?' })
  const remove = confirm.getByRole('button', { name: 'Remove elevation' })
  await expect(confirm.getByRole('checkbox')).toHaveCount(0)
  await remove.click()
  await expect(confirm.getByRole('checkbox')).toBeVisible()
  await expect(remove).toBeDisabled()
  expect(stops).toBe(0)
  await confirm.getByRole('checkbox').check()
  await remove.click()
  await expect(confirm).toBeHidden()
  expect(stops).toBe(1)
})

test('retries a failed scope snapshot for a completed elevated archive', async ({ page }) => {
  const now = Date.now()
  const finished = new Date(now).toISOString()
  const expiresAt = new Date(now + 60_000).toISOString()
  let elevated = true
  let historyReady = false
  let unavailableSnapshots = 0
  await page.clock.install({ time: now })
  await page.route('**/api/session', route => route.fulfill({ json: {
    authenticated: true, mode: 'pam', user: { username: 'alex' }, elevation_available: true, elevated,
    ...(elevated ? { elevation_expires_at: expiresAt } : {}),
  } }))
  await page.route('**/api/fs/dir**', route => route.fulfill({ json: { path: '/', entries: [] } }))
  await page.route('**/api/fs/operations', route => {
    if (!elevated && !historyReady) {
      unavailableSnapshots++
      return route.fulfill({ status: 502, json: { error: 'History is temporarily unavailable' } })
    }
    return route.fulfill({ json: { operations: [{ id: 'archive', kind: 'archive', sources: ['/archive-source.txt'],
      state: 'completed', phase: 'completed', started_at: finished, updated_at: finished, finished_at: finished, elevated: true, elevation_ended: !elevated }],
    elevated_work_in_progress: false } })
  })
  await page.goto('/')
  const dialog = await openTaskHistory(page)
  await taskRow(dialog, 'archive-source.txt').click()
  const download = dialog.getByRole('button', { name: 'Download Archive archive-source.txt', exact: true })
  await expect(download).toBeVisible()

  elevated = false
  await page.clock.fastForward(61_000)
  await expect.poll(() => unavailableSnapshots).toBeGreaterThan(0)
  historyReady = true
  await page.clock.fastForward(6_000)
  await expect(download).toHaveCount(0)
  await expect(taskRow(dialog, 'archive-source.txt')).toBeVisible()
})

test('refreshes the session when another tab changes the suspension worker scope', async ({ page }) => {
  const expiresAt = new Date(Date.now() + 60_000).toISOString()
  let elevated = false
  let changed = false
  const reads: string[] = []
  await page.route('**/api/session', route => route.fulfill({ json: {
    authenticated: true, mode: 'pam', user: { username: 'alex' }, elevation_available: true, elevated,
    ...(elevated ? { elevation_expires_at: expiresAt } : {}),
  } }))
  await page.route('**/api/fs/jobs/suspension', route => {
    const scope = route.request().headers()['x-webfile-worker-scope']
    if (route.request().method() === 'PUT' && !changed) {
      expect(scope).toBe('normal')
      changed = true
      elevated = true
      return route.fulfill({ status: 409, json: { code: 'worker_scope_changed', error: 'The background worker changed.' } })
    }
    reads.push(scope)
    return route.fulfill({ json: { thumbnails: scope === expiresAt, folder_sizes: false } })
  })
  await page.goto('/')
  const dialog = await openJobs(page)
  await dialog.getByRole('button', { name: 'Workers', exact: true }).click()
  await page.getByRole('menuitem', { name: 'Suspend background thumbnails', exact: true }).click()
  await expect(dialog.getByText('Background thumbnails suspended', { exact: true })).toBeVisible()
  expect(reads).toContain('normal')
  expect(reads).toContain(expiresAt)
})
