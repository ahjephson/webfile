import { openTaskHistory, selectTask, taskRow } from './task-views'
import { expect, test, type Locator, type Page } from '@playwright/test'
import { featureFixture } from './feature-fixture'

const taskReconciliationInterval = 5_000

const task = (id: string, state: string, updated = 1) => ({ id, kind: 'upload', sources: [`/docs/${id}.txt`],
  state, phase: state, message: state, bytes_done: 1, bytes_total: 10,
  progress_done: 1, progress_total: 10, progress_unit: 'bytes', cancellable: state === 'running',
  started_at: '2000-01-01T00:00:00Z', updated_at: `2000-01-01T00:00:00.00000${updated}Z` })

test('bursts of task notifications update one toast and keep failure details visible', async ({ page }) => {
  await page.clock.install()
  const realtime = await taskFolder(page)
  await page.route('**/api/fs/operations', route => route.fulfill({ json: { operations: [] } }))
  await page.goto('/#path=%2Fdocs')
  await expect.poll(realtime.connected).toBe(true)
  const report = (operation: Record<string, unknown>) => realtime.send({ type: 'operation-updated', operation })
  const toast = page.locator('.p-toast').getByRole('alert')

  report({ ...task('first-archive', 'completed'), kind: 'extract', message: 'Extracted 25 files' })
  await expect(toast.getByText('Extract complete', { exact: true })).toBeVisible()
  await expect(toast).not.toContainText('Extracted 25 files')
  await toast.evaluate(element => element.setAttribute('data-test-instance', 'original'))

  for (let index = 0; index < 10; index++) {
    report({ ...task(`archive-${index}`, 'completed'), kind: 'extract', message: `Extracted ${index + 1} files` })
  }
  for (const skipped of [2, 5]) {
    report({ ...task(`skipped-archive-${skipped}`, 'completed'), kind: 'extract',
      message: `Extracted 10 files · skipped ${skipped} existing files · archive kept because files were skipped` })
  }
  report({ ...task('failed-copy', 'failed'), kind: 'copy', error: 'Disk full' })
  await expect(toast).toHaveCount(1)
  await expect(toast).toContainText('14 task notifications')
  await expect(toast).toHaveAttribute('data-test-instance', 'original')
  await expect(toast).toContainText('11 × Extract complete')
  await expect(toast).toContainText('2 × Extract complete. Skipped existing files · archive kept because files were skipped')
  await expect(toast).toContainText('Copy failed. Disk full')
  await page.clock.fastForward(2_600)
  await expect(toast).toContainText('Copy failed. Disk full')

  await toast.getByRole('button', { name: 'Close', exact: true }).click()
  await expect(toast).toHaveCount(0)
  report({ ...task('another-copy', 'completed'), kind: 'copy', message: 'Copied files' })
  await expect(toast.getByText('Copy complete', { exact: true })).toBeVisible()
  await page.clock.fastForward(3_000)
  await expect(toast).toHaveCount(0)
})

test('a large queue recovers dropped task updates without waiting for the next poll', async ({ page }) => {
  const realtime = await taskFolder(page)
  const archive = (index: number, finished = false) => ({
    ...task(`archive-${index}`, finished ? 'completed' : index === 0 ? 'running' : 'queued', finished ? 2 : 1),
    kind: 'extract', queue_position: finished || index === 0 ? 0 : index,
  })
  let queue = Array.from({ length: 400 }, (_, index) => archive(index))
  let requests = 0
  await page.route('**/api/fs/operations', route => {
    requests++
    return route.fulfill({ json: { operations: queue } })
  })
  await page.goto('/#path=%2Fdocs')
  await expect.poll(realtime.connected).toBe(true)
  const badge = page.getByRole('button', { name: 'Open tasks', exact: true }).locator('.p-badge')
  await expect(badge).toHaveText('400')
  await page.waitForLoadState('networkidle')
  const initialRequests = requests

  queue[0] = archive(0, true)
  realtime.send({ type: 'operation-updated', operation: queue[0] })
  await expect(badge).toHaveText('399')
  for (const index of [1, 2, 3]) queue[index] = archive(index, true)
  for (let index = 0; index < 12; index++) {
    realtime.send({ type: 'operations-invalidated', reason: 'overflow' })
  }
  await expect(badge).toHaveText('396', { timeout: 2_000 })
  expect(requests).toBe(initialRequests + 1)
})

test('an open task drawer refreshes queue positions from a single invalidation', async ({ page }) => {
  const realtime = await taskFolder(page)
  const waiting = [1, 2].map(index => ({
    ...task(`archive-${index}`, 'queued'), kind: 'extract', queue_position: index, cancellable: true,
  }))
  await page.route('**/api/fs/operations', route => route.fulfill({ json: { operations: waiting } }))
  await page.goto('/#path=%2Fdocs')
  await expect.poll(realtime.connected).toBe(true)
  await page.getByRole('button', { name: 'Open tasks', exact: true }).click()
  const moveFirst = page.getByRole('button', { name: 'Move Extract archive-1.txt up', exact: true })
  await expect(moveFirst).toBeDisabled()
  waiting[0].queue_position = 2
  waiting[1].queue_position = 1
  realtime.send({ type: 'operations-invalidated', reason: 'queue' })
  await expect(moveFirst).toBeEnabled({ timeout: 2_000 })
})

test('expired partial uploads show restart guidance and can be removed from history', async ({ page }) => {
  const error = 'The partial upload expired. Select the file again to start over.'
  await page.route('**/api/fs/operations', route => route.fulfill({ json: { operations: [
    { ...task('expired', 'failed'), phase: 'expired', error },
    task('resumable', 'failed'),
  ] } }))
  await page.goto('/')
  const history = await openTaskHistory(page)
  const expired = await selectTask(history, 'expired.txt')
  await expect(expired.getByText(error, { exact: true })).toBeVisible()
  await expect(expired.getByRole('button', { name: /Remove .* from history/ })).toBeVisible()
  await expect(expired.getByRole('button', { name: 'Discard partial upload' })).toHaveCount(0)
  const resumable = await selectTask(history, 'resumable.txt')
  await expect(resumable.getByRole('button', { name: 'Discard partial upload' })).toBeVisible()
})

for (const rejectedRequest of ['init-response', 'chunk']) {
  for (const blockedReport of [false, true]) {
    test(`proxy 500 on ${rejectedRequest} fails the task${blockedReport ? ' even while failure reports are blocked and after reload' : ''}`, async ({ page }) => {
      if (blockedReport) await page.clock.install()
      const fixture = await featureFixture(page, 'proxy-upload-failure')
      let reportsBlocked = blockedReport
      let initial: { upload: { id: string; source_modified: number }; operation: { id: string; attempt_id: string } } | undefined
      await page.route('**/api/fs/uploads/init', async route => {
        const response = await route.fetch()
        initial = await response.json()
        if (rejectedRequest === 'init-response') {
          await route.fulfill({ status: 500, contentType: 'text/html', body: '<html>nginx upstream failure</html>' })
        } else await route.fulfill({ response })
      })
      await page.route('**/api/fs/uploads/chunk?**', route => route.fulfill({ status: 500, contentType: 'text/html', body: '<html>nginx upload failure</html>' }))
      await page.route('**/api/fs/uploads/failure', async route => {
        if (reportsBlocked) await route.fulfill({ status: 502, contentType: 'text/html', body: '<html>nginx unavailable</html>' })
        else await route.continue()
      })
      await page.goto(`/#path=${encodeURIComponent(fixture.path)}`)
      const name = `proxy-${fixture.path.split('/').pop()}.txt`
      await page.locator('input[type=file]').setInputFiles({ name, mimeType: 'text/plain', buffer: Buffer.from('data') })
      await expect.poll(() => initial?.operation.id).toBeTruthy()
      const readTask = async () => (await (await page.request.get('/api/fs/operations')).json()).operations.find((op: { id: string }) => op.id === initial!.operation.id)
      await expect(page.getByRole('button', { name: 'Open tasks', exact: true })).toBeVisible()
      let history = await openTaskHistory(page)
      await selectTask(history, name)
      const upload = page.getByRole('dialog', { name: 'Tasks', exact: true }).getByRole('article')
      await expect(upload.locator('[data-task-status]')).toHaveText('failed', { timeout: 10000 })
      await expect(upload.getByText('The transfer was interrupted. Please try again to resume it.', { exact: true })).toBeVisible()
      if (blockedReport) {
        // Neither rejected request reached the backend's first-chunk transition.
        expect((await readTask()).state).toBe('queued')
        await page.reload()
        history = await openTaskHistory(page)
        await expect(history.getByRole('article').locator('[data-task-status]')).toHaveText('failed')
        await expect(upload.getByRole('button', { name: 'Cancel', exact: true })).toHaveCount(0)
        reportsBlocked = false
        await page.clock.fastForward(taskReconciliationInterval)
      }
      await expect.poll(async () => (await readTask()).state, { timeout: 12000 }).toBe('failed')
      expect((await readTask()).error).toBe('The transfer was interrupted. Please try again to resume it.')
      // The report retains staging. Retry the same file identity and publish it.
      const resumedResponse = await page.request.post('/api/fs/uploads/init', { data: {
        dir: fixture.path, name, size: 4, last_modified: initial!.upload.source_modified,
      } })
      expect(resumedResponse.ok()).toBe(true)
      const resumed = await resumedResponse.json()
      expect(resumed.upload.id).toBe(initial!.upload.id)
      expect(resumed.operation.attempt_id).not.toBe(initial!.operation.attempt_id)
      const completed = await page.request.put(`/api/fs/uploads/chunk?id=${resumed.upload.id}&offset=0&attempt_id=${resumed.operation.attempt_id}`, { data: 'data', headers: { 'Content-Type': 'application/octet-stream' } })
      expect(completed.ok()).toBe(true)
      expect((await completed.json()).operation.state).toBe('completed')
      await expect.poll(() => fixture.read(`${fixture.path}/${name}`)).toBe('data')
    })
  }
}

test('real task failures expose a useful reason without server paths, including after reload', async ({ page }) => {
  const fixture = await featureFixture(page, 'task-error-privacy', { openRoot: true })
  const name = `source-${fixture.path.split('/').pop()}.txt`
  await fixture.write(`${fixture.path}/${name}`, 'source')
  const started = await fixture.start('copy', [`${fixture.path}/${name}`], `${fixture.path}/missing-destination`)
  let failed: { state: string; error?: string } | undefined
  await expect.poll(async () => {
    const response = await page.request.get('/api/fs/operations')
    failed = (await response.json()).operations.find((operation: { id: string }) => operation.id === started.id)
    return failed?.state
  }).toBe('failed')
  expect(failed?.error).toBe('The file or folder no longer exists.')
  for (const reload of [false, true]) {
    if (reload) await page.reload()
    const history = await openTaskHistory(page)
    const task = await selectTask(history, name)
    await expect(task.locator('[data-task-status]')).toHaveText('failed')
    await expect(task.getByText('The file or folder no longer exists.', { exact: true })).toBeVisible()
    await expect(task).not.toContainText(/lstat|\/home\/|\/tmp\/|\.part/)
    await history.getByRole('button', { name: 'Close', exact: true }).click()
  }
})

test('upload HTTP 500 reconciles failed history without a WebSocket event', async ({ page }) => {
  await taskFolder(page)
  let failed = false
  const running = task('retry', 'running')
  await page.route('**/api/fs/operations', route => route.fulfill({ json: { operations: failed
    ? [{ ...task('retry', 'failed', 2), error: 'Disk full', cancellable: false }] : [] } }))
  await page.route('**/api/fs/uploads/init', route => route.fulfill({ json: {
    upload: { id: 'retry', offset: 0, size: 1 }, operation: running,
  } }))
  await page.route('**/api/fs/uploads/chunk?**', route => {
    failed = true
    return route.fulfill({ status: 500, json: { error: 'Disk full' } })
  })
  await page.goto('/#path=%2Fdocs')
  await page.locator('input[type=file]').setInputFiles({ name: 'retry.txt', mimeType: 'text/plain', buffer: Buffer.from('x') })
  const upload = await selectTask(await openTaskHistory(page), 'Upload retry.txt')
  await expect(upload.locator('[data-task-status]')).toHaveText('failed')
  await expect(upload.getByText('Disk full', { exact: true })).toBeVisible()
  await expect(upload.getByRole('button', { name: 'Cancel', exact: true })).toHaveCount(0)
})

for (const kind of ['upload', 'copy', 'move', 'delete', 'extract', 'archive']) {
  test(`${kind} reconciles a dropped failure event while tasks remain closed`, async ({ page }) => {
    await page.clock.install()
    await taskFolder(page)
    let failed = false, reads = 0
    await page.route('**/api/fs/operations', route => {
      reads++
      return route.fulfill({ json: { operations: [{ ...task('lost', failed ? 'failed' : 'running', failed ? 2 : 1), kind,
        error: failed ? 'Filesystem write failed' : undefined, cancellable: !failed }] } })
    })
    await page.goto('/#path=%2Fdocs')
    await expect(page.getByRole('button', { name: 'Open tasks', exact: true }).getByText('1', { exact: true })).toBeVisible()
    const poll = page.waitForResponse('**/api/fs/operations')
    await page.clock.fastForward(taskReconciliationInterval)
    await (await poll).finished()
    await expect.poll(() => reads).toBeGreaterThanOrEqual(2)
    failed = true
    await page.clock.fastForward(taskReconciliationInterval)
    await expect(page.getByText(/^(Upload|Copy|Move|Delete|Extract|Archive) failed$/, { exact: true })).toBeVisible({ timeout: 10000 })
    const operation = await selectTask(await openTaskHistory(page), 'lost.txt')
    await expect(operation.locator('[data-task-status]')).toHaveText('failed')
    await expect(operation.getByText('Filesystem write failed', { exact: true })).toBeVisible()
    await expect(operation.getByRole('button', { name: 'Cancel', exact: true })).toHaveCount(0)
  })
}

test('copy and move progress preserve filename casing', async ({ page }) => {
  await taskFolder(page)
  const operations = [
    { ...task('copy-case', 'running'), kind: 'copy', phase: 'copying', sources: ['/docs/lowercase eBook.pdf'], message: 'Copying lowercase eBook.pdf' },
    { ...task('move-case', 'running'), kind: 'move', phase: 'copying', sources: ['/docs/mixedCase notes.txt'], message: 'Moved mixedCase notes.txt' },
  ]
  await page.route('**/api/fs/operations', route => route.fulfill({ json: { operations } }))
  await page.goto('/#path=%2Fdocs')
  await page.getByRole('button', { name: 'Open tasks', exact: true }).click()

  const drawer = page.getByRole('complementary')
  for (const operation of operations) {
    const message = drawer.getByText(operation.message, { exact: true })
    await expect(message).toBeVisible()
    await expect(message).toHaveCSS('text-transform', 'none')
  }
})

test('a cross-disk move with a retained source warns while the task pane is closed', async ({ page }) => {
  await page.clock.install()
  await taskFolder(page)
  const running = { ...task('partial-folder', 'running'), kind: 'move', sources: ['/docs/partial-folder'] }
  const detail = 'Source folder /docs/partial-folder was kept because it still contains items.'
  let operation = { ...running, diagnostics: [] as { warning: boolean; phase: string; detail: string }[] }
  await page.route('**/api/fs/operations', route => route.fulfill({ json: { operations: [operation] } }))
  await page.goto('/#path=%2Fdocs')
  await expect(page.getByRole('button', { name: 'Open tasks', exact: true }).getByText('1', { exact: true })).toBeVisible()
  operation = { ...running, state: 'completed', phase: 'completed', updated_at: '2000-01-01T00:00:02Z', cancellable: false,
    message: '2 processed · 0 skipped · 1 source folder retained',
    diagnostics: [{ warning: true, phase: 'removing_source', detail }] }
  await page.clock.fastForward(taskReconciliationInterval)
  await expect(page.getByText('Move completed with warnings', { exact: true })).toBeVisible({ timeout: 10000 })
  const history = await openTaskHistory(page)
  await history.getByLabel('Filter by status').selectOption('attention')
  const result = await selectTask(history, 'partial-folder')
  await expect(result.getByText(detail, { exact: true })).toBeVisible()
})

test('large-folder deletion shows an indeterminate bar and removed count without inventing a total', async ({ page }) => {
  const realtime = await taskFolder(page)
  const operation = { ...task('large-folder', 'running'), kind: 'delete', phase: 'deleting', sources: ['/docs/large-folder'],
    message: 'Deleting large-folder', progress_done: 25, progress_total: 0, progress_unit: 'items',
    bytes_done: 0, bytes_total: 0, items_done: 25, items_total: 0 }
  await page.route('**/api/fs/operations', route => route.fulfill({ json: { operations: [operation] } }))
  await page.goto('/#path=%2Fdocs')
  await page.getByRole('button', { name: 'Open tasks', exact: true }).click()
  const deletion = page.getByRole('complementary').getByRole('article').filter({ hasText: 'Delete large-folder' })
  await expect(deletion.getByText('Deleting large-folder', { exact: true })).toBeVisible()
  await expect(deletion.getByText('25 items', { exact: true })).toBeVisible()
  const progress = deletion.getByRole('progressbar', { name: 'Delete large-folder progress', exact: true })
  await expect(progress).toBeVisible()
  await expect(progress).not.toHaveAttribute('aria-valuenow')
  await expect(progress).toHaveAttribute('aria-valuetext', '25 items')
  const indicator = progress.locator('.webfile-indeterminate')
  const transform = await indicator.evaluate(element => getComputedStyle(element).transform)
  await expect.poll(() => indicator.evaluate(element => getComputedStyle(element).transform)).not.toBe(transform)
  realtime.send({ type: 'operation-updated', operation: { ...operation, progress_done: 256, items_done: 256,
    updated_at: '2000-01-01T00:00:02Z' } })
  await expect(deletion.getByText('256 items', { exact: true })).toBeVisible()
  await expect(progress).toHaveAttribute('aria-valuetext', '256 items')
  await expect(deletion.getByText(/\/ 0 items/)).toHaveCount(0)
  await expect(deletion.getByRole('button', { name: 'Cancel', exact: true })).toBeVisible()
  await page.emulateMedia({ reducedMotion: 'reduce' })
  await expect(indicator).toHaveCSS('transform', 'none')
  const barWidth = (await progress.boundingBox())!.width
  await expect.poll(async () => (await indicator.boundingBox())!.width).toBeCloseTo(barWidth, 0)
  realtime.send({ type: 'operation-updated', operation: { ...operation, state: 'cancelling', phase: 'cancelling', cancellable: false,
    progress_done: 256, items_done: 256, updated_at: '2000-01-01T00:00:03Z' } })
  await expect(deletion).toHaveAttribute('data-task-state', 'cancelling')
  await expect(progress).toBeVisible()
  await expect(progress).not.toHaveAttribute('aria-valuenow')
  realtime.send({ type: 'operation-updated', operation: { ...operation, state: 'completed', phase: 'completed', cancellable: false,
    message: 'Deleted 256 items', progress_done: 256, progress_total: 256, items_done: 256, items_total: 256,
    updated_at: '2000-01-01T00:00:04Z', finished_at: '2000-01-01T00:00:04Z' } })
  await expect(taskRow(await openTaskHistory(page), 'Delete large-folder')).toBeVisible()
  await expect(deletion.getByRole('progressbar')).toHaveCount(0)
})

test('delete progress switches from scanning to a counted bar and retains it during cancellation', async ({ page }) => {
  const realtime = await taskFolder(page)
  const operation = { ...task('counted-folder', 'running'), kind: 'delete', phase: 'scanning', sources: ['/docs/counted-folder'],
    message: 'Scanning', progress_done: 0, progress_total: 0, progress_unit: '',
    bytes_done: 0, bytes_total: 0, items_done: 0, items_total: 0 }
  await page.route('**/api/fs/operations', route => route.fulfill({ json: { operations: [operation] } }))
  await page.goto('/#path=%2Fdocs')
  await page.getByRole('button', { name: 'Open tasks', exact: true }).click()
  const deletion = page.getByRole('complementary').getByRole('article').filter({ hasText: 'Delete counted-folder' })
  const progress = deletion.getByRole('progressbar')
  await expect(deletion.getByText('Scanning', { exact: true })).toBeVisible()
  await expect(progress).not.toHaveAttribute('aria-valuenow')
  await expect(progress.locator('.webfile-indeterminate')).toBeVisible()
  const counted = { ...operation, phase: 'deleting', message: 'Deleting counted-folder', progress_done: 25, progress_total: 100,
    progress_unit: 'items', items_done: 25, items_total: 100, updated_at: '2000-01-01T00:00:02Z' }
  realtime.send({ type: 'operation-updated', operation: counted })
  await expect(progress).toHaveAttribute('aria-valuenow', '25')
  await expect(progress.locator('.webfile-indeterminate')).toHaveCount(0)
  await expect(deletion.getByText('25 / 100 items', { exact: true })).toBeVisible()
  realtime.send({ type: 'operation-updated', operation: { ...counted, progress_done: 50, items_done: 50,
    updated_at: '2000-01-01T00:00:03Z' } })
  await expect(progress).toHaveAttribute('aria-valuenow', '50')
  realtime.send({ type: 'operation-updated', operation: { ...counted, state: 'cancelling', phase: 'cancelling', cancellable: false,
    progress_done: 50, items_done: 50, updated_at: '2000-01-01T00:00:04Z' } })
  await expect(deletion).toHaveAttribute('data-task-state', 'cancelling')
  await expect(progress).toHaveAttribute('aria-valuenow', '50')
  await expect(progress).toHaveAttribute('aria-valuetext', '50 / 100 items')
})

test('multi-item copy and move details list source paths in active tasks and history', async ({ page }) => {
  await taskFolder(page)
  const sources = ['/docs/first/report.txt', '/docs/second/report.txt']
  const destination = '/docs/destination'
  const copy = { ...task('multiple-copy', 'running'), kind: 'copy', sources, destination }
  const move = { ...task('multiple-move', 'completed'), kind: 'move', sources, destination, message: 'Move completed' }
  await page.route('**/api/fs/operations', route => route.fulfill({ json: { operations: [copy, move] } }))
  await page.goto('/#path=%2Fdocs')
  await page.getByRole('button', { name: 'Open tasks', exact: true }).click()
  const panel = page.getByRole('complementary')
  async function checkDetails(transfer: Locator) {
    const details = transfer.locator('details')
    await expect(details).not.toHaveAttribute('open', '')
    await details.getByText('Details', { exact: true }).click()
    await expect(details.getByRole('listitem')).toHaveText(sources)
    await expect(details.getByText(destination, { exact: true })).toBeVisible()
  }
  await checkDetails(panel.getByRole('article').filter({ hasText: 'Copy 2 items' }))
  const finishedMove = await selectTask(await openTaskHistory(page), 'Move 2 items')
  await checkDetails(finishedMove)
  await expect(finishedMove.getByText('Move completed', { exact: true })).toBeVisible()
})

test('transfer progress retains its main details without redundant file phase text', async ({ page }) => {
  const realtime = await taskFolder(page)
  const operation = { ...task('folder', 'running'), kind: 'move', phase: 'scanning', message: 'Scanning',
    progress_done: 0, progress_total: 0, progress_unit: '', bytes_done: 0, bytes_total: 0 }
  await page.route('**/api/fs/operations', route => route.fulfill({ json: { operations: [operation] } }))
  await page.goto('/#path=%2Fdocs')
  await page.getByRole('button', { name: 'Open tasks', exact: true }).click()
  const panel = page.getByRole('complementary')
  const transfer = panel.getByRole('article').filter({ hasText: 'Move folder.txt' })
  await expect(transfer.getByText('Scanning', { exact: true })).toHaveCount(1)
  let updated = 2
  for (const phase of ['copying', 'flushing', 'publishing', 'removing_source', 'copying']) {
    realtime.send({ type: 'operation-updated', operation: { ...operation, phase, message: 'Copying folder',
      progress_done: updated, progress_total: 10, progress_unit: 'bytes', bytes_done: updated, bytes_total: 10, bytes_per_second: 10485760,
      updated_at: `2000-01-01T00:00:0${updated++}Z` } })
    await expect(transfer.getByRole('progressbar')).toHaveAttribute('aria-valuenow', `${(updated - 1) * 10}`)
    await expect(transfer.getByText('Copying folder', { exact: true })).toBeVisible()
    await expect(transfer.getByText(/10\.0 MiB\/s$/)).toBeVisible()
    await expect(transfer.getByText(/^(Copying|Flushing|Publishing)$/)).toHaveCount(0)
    await expect(transfer.getByText(/B.*·.*(Copying|Flushing|Publishing)/)).toHaveCount(0)
  }
  realtime.send({ type: 'operation-updated', operation: { ...operation, phase: 'flushing', message: 'Copying folder',
    progress_done: 6, progress_total: 10, progress_unit: 'bytes', bytes_done: 6, bytes_total: 10, bytes_per_second: 0,
    updated_at: '2000-01-01T00:00:09Z' } })
  await expect(transfer.getByText('6 B / 10 B · 0 B/s', { exact: true })).toBeVisible()
  await expect(transfer.getByText('Waiting for disk…', { exact: true })).toBeVisible()
})

test('transfer bar advances below a whole percent and keeps final disk writes active', async ({ page }) => {
  const realtime = await taskFolder(page)
  const operation = { ...task('music', 'running'), kind: 'move', phase: 'copying', message: 'Copying music',
    progress_done: 100, progress_total: 100000, progress_unit: 'bytes', bytes_done: 100, bytes_total: 100000,
    bytes_per_second: 10485760 }
  await page.route('**/api/fs/operations', route => route.fulfill({ json: { operations: [operation] } }))
  await page.goto('/#path=%2Fdocs')
  await page.getByRole('button', { name: 'Open tasks', exact: true }).click()
  const transfer = page.getByRole('complementary').getByRole('article').filter({ hasText: 'Move music.txt' })
  const progress = transfer.getByRole('progressbar')
  await expect(progress).toHaveAttribute('aria-valuenow', '0.1')
  await expect(progress.locator('div')).toHaveAttribute('style', 'width: 0.1%;')
  realtime.send({ type: 'operation-updated', operation: { ...operation, progress_done: 200, bytes_done: 200,
    updated_at: '2000-01-01T00:00:02Z' } })
  await expect(progress).toHaveAttribute('aria-valuenow', '0.2')
  await expect(progress.locator('div')).toHaveAttribute('style', 'width: 0.2%;')
  const finishing = { ...operation, phase: 'flushing', progress_done: 100000, bytes_done: 100000,
    updated_at: '2000-01-01T00:00:03Z' }
  realtime.send({ type: 'operation-updated', operation: finishing })
  await expect(progress).toHaveAttribute('aria-valuenow', '100')
  await expect(transfer.getByText('Finishing…', { exact: true })).toBeVisible()
  await expect(transfer).toHaveAttribute('data-task-state', 'running')
  await expect(page.getByText('Move complete', { exact: true })).toHaveCount(0)
  realtime.send({ type: 'operation-updated', operation: { ...finishing, state: 'completed', phase: 'completed', cancellable: false,
    finished_at: '2000-01-01T00:00:04Z', updated_at: '2000-01-01T00:00:04Z' } })
  await expect(transfer.getByText('Finishing…', { exact: true })).toHaveCount(0)
  await expect(page.getByText('Move complete', { exact: true })).toBeVisible()
})

async function taskFolder(page: Page) {
  await page.route('**/api/session', route => route.fulfill({ json: { authenticated: true, mode: 'none', user: { username: 'tasks-test' } } }))
  await page.route('**/api/preferences', route => route.fulfill({ json: { view_mode: 'list' } }))
  await page.route('**/api/fs/dir**', route => route.fulfill({ json: { path: '/docs', entries: [] } }))
  await page.route('**/api/fs/thumbnails/jobs', route => route.fulfill({ json: { jobs: [] } }))
  let send: ((message: unknown) => void) | undefined
  await page.routeWebSocket('**/api/fs/ws', socket => { send = message => socket.send(JSON.stringify(message)) })
  return { connected: () => !!send, send: (message: unknown) => send?.(message) }
}

test('manual folder size completion updates the tracked ancestor in an open listing', async ({ page }) => {
  const realtime = await taskFolder(page)
  let size = 10
  await page.route('**/api/fs/dir**', route => route.fulfill({ json: { path: '/docs', entries: [{
    path: '/docs/media', name: 'media', is_dir: true, size, size_status: 'ready', size_managed: true,
    modified: '2000-01-01T00:00:00Z', mode: 'drwxr-xr-x',
  }] } }))
  await page.route('**/api/fs/operations', route => route.fulfill({ json: { operations: [] } }))
  await page.goto('/#path=%2Fdocs')
  const row = page.locator('[data-drop-directory="/docs/media"]')
  await expect(row.getByText('10 B', { exact: true })).toBeVisible()
  const operation = { ...task('folder-sizes', 'running'), kind: 'calculate_size', sources: ['/docs/media/series/season'] }
  realtime.send({ type: 'operation-updated', operation })
  await expect(page.getByRole('button', { name: 'Jobs (1 active or queued)' })).toBeVisible()
  size = 24
  realtime.send({ type: 'operation-updated', operation: {
    ...operation, state: 'completed', cancellable: false, updated_at: task('folder-sizes', 'completed', 2).updated_at,
    size_rollup_root: '/docs/media',
  } })
  await expect(row.getByText('24 B', { exact: true })).toBeVisible()
})

test('publishing a deferred rollup refreshes the listing after a paused parent is cancelled', async ({ page }) => {
  const realtime = await taskFolder(page)
  const parent = { ...task('parent-size', 'running'), kind: 'calculate_size', sources: ['/docs/media'], paused: true }
  const child = { ...task('child-size', 'running'), kind: 'calculate_size', sources: ['/docs/media/season'] }
  let size = 10
  let reads = 0
  await page.route('**/api/fs/dir**', route => {
    reads++
    return route.fulfill({ json: { path: '/docs', entries: [{
      path: '/docs/media', name: 'media', is_dir: true, size, size_status: 'ready', size_managed: true,
      modified: '2000-01-01T00:00:00Z', mode: 'drwxr-xr-x',
    }] } })
  })
  await page.route('**/api/fs/operations', route => route.fulfill({ json: { operations: [parent, child] } }))
  await page.goto('/#path=%2Fdocs')
  const row = page.locator('[data-drop-directory="/docs/media"]')
  await expect(page.getByRole('button', { name: 'Jobs (2 active or queued)' })).toBeVisible()
  await expect(row.getByText('10 B', { exact: true })).toBeVisible()
  const initialReads = reads
  realtime.send({ type: 'operation-updated', operation: {
    ...child, state: 'completed', cancellable: false, updated_at: task('child-size', 'completed', 2).updated_at,
    size_rollup_root: '/docs/media',
  } })
  await expect.poll(() => reads).toBeGreaterThan(initialReads)
  await expect(row.getByText('10 B', { exact: true })).toBeVisible()
  realtime.send({ type: 'operation-updated', operation: {
    ...parent, state: 'cancelled', paused: false, cancellable: false, updated_at: task('parent-size', 'cancelled', 2).updated_at,
  } })
  await expect(page.getByRole('button', { name: 'Jobs (0 active or queued)' })).toBeVisible()
  size = 24
  realtime.send({ type: 'managed-sizes-updated', managed_sizes: { scope: '/docs/media', paths: ['/docs/media'] } })
  await expect(row.getByText('24 B', { exact: true })).toBeVisible()
})

test('a proxy failure still fails newer realtime progress when history and reporting are unavailable', async ({ page }) => {
  const realtime = await taskFolder(page)
  const running = { ...task('newer-progress', 'running'), attempt_id: 'a'.repeat(32) }
  await page.route('**/api/fs/operations', route => route.fulfill({ status: 502, body: 'proxy unavailable' }))
  await page.route('**/api/fs/uploads/failure', route => route.fulfill({ status: 502, body: 'proxy unavailable' }))
  await page.route('**/api/fs/uploads/init', route => route.fulfill({ json: { upload: { id: 'newer-progress', offset: 0, size: 4 }, operation: running } }))
  await page.route('**/api/fs/uploads/chunk?**', async route => {
    realtime.send({ type: 'operation-updated', operation: { ...running, bytes_done: 2, progress_done: 2, updated_at: '2000-01-01T00:00:01Z' } })
    await page.getByRole('button', { name: 'Open tasks', exact: true }).click()
    await expect(page.getByRole('complementary').getByRole('article').getByRole('progressbar')).toHaveAttribute('aria-valuenow', '20')
    await route.fulfill({ status: 500, contentType: 'text/html', body: '<html>nginx error</html>' })
  })
  await page.goto('/#path=%2Fdocs')
  await page.locator('input[type=file]').setInputFiles({ name: 'newer-progress.txt', mimeType: 'text/plain', buffer: Buffer.from('data') })
  const panel = page.getByRole('complementary', { name: 'Tasks', exact: true })
  await expect(panel).toBeVisible()
  await expect(panel.getByRole('article').filter({ hasText: 'newer-progress.txt' })).toHaveCount(0)
  const upload = await selectTask(await openTaskHistory(page), 'newer-progress.txt')
  await expect(upload.locator('[data-task-status]')).toHaveText('failed')
})

for (const action of ['clear', 'remove']) {
  test(`a delayed history response cannot undo ${action} while live active updates are retained`, async ({ page }) => {
    const realtime = await taskFolder(page)
    let reads = 0, removed = false
    let release!: () => void
    const held = new Promise<void>(resolve => { release = resolve })
    await page.route('**/api/fs/operations', async route => {
      const index = ++reads
      const snapshot = removed ? [] : [task('finished', 'completed')]
      if (index === 2) await held
      await route.fulfill({ json: { operations: snapshot } })
    })
    await page.route('**/api/fs/operations/history?scope=file_tasks', route => { removed = true; return route.fulfill({ json: { removed: 1 } }) })
    await page.route('**/api/fs/operations/finished', route => { removed = true; return route.fulfill({ status: 204 }) })
    await page.goto('/#path=%2Fdocs')
    await expect.poll(() => reads).toBe(2)
    const history = await openTaskHistory(page)
    await expect(taskRow(history, 'Upload finished.txt')).toBeVisible()
    if (action === 'clear') {
      await history.getByRole('button', { name: 'Actions', exact: true }).click()
      await page.getByRole('menuitem', { name: 'Clear task history', exact: true }).click()
      await page.getByRole('alertdialog', { name: 'Clear task history' }).getByRole('button', { name: 'Clear history', exact: true }).click()
    } else {
      const selected = await selectTask(history, 'Upload finished.txt')
      await selected.getByRole('button', { name: 'Remove Upload finished.txt from history', exact: true }).click()
      await page.getByRole('alertdialog', { name: 'Remove task from history' }).getByRole('button', { name: 'Remove', exact: true }).click()
    }
    await expect(taskRow(history, 'Upload finished.txt')).toHaveCount(0)
    realtime.send({ type: 'operation-updated', operation: task('active', 'running', 2) })
    const panel = page.getByRole('complementary')
    await expect(panel.getByText('Upload active.txt', { exact: true })).toBeVisible()
    release()
    await page.waitForLoadState('networkidle')
    await expect(taskRow(history, 'Upload finished.txt')).toHaveCount(0)
    await expect(panel.getByText('Upload active.txt', { exact: true })).toBeVisible()
  })
}

test('reused upload IDs show each new run and reject stale updates from earlier runs', async ({ page }) => {
  await page.clock.install()
  const realtime = await taskFolder(page)
  await page.route('**/api/fs/operations', route => route.fulfill({ json: { operations: [task('repeat', 'completed')] } }))
  await page.goto('/#path=%2Fdocs')
  const history = await openTaskHistory(page)
  const panel = page.getByRole('complementary')
  await expect(taskRow(history, 'Upload repeat.txt')).toBeVisible()
  for (const update of [2, 4]) {
    realtime.send({ type: 'operation-updated', operation: task('repeat', 'running', update) })
    await expect(page.getByRole('button', { name: 'Collapse Active (1)', exact: true })).toBeVisible()
    await expect(panel.getByRole('button', { name: 'Cancel', exact: true })).toBeVisible()
    realtime.send({ type: 'operation-updated', operation: task('repeat', 'completed', update - 1) })
    await expect(panel.getByRole('button', { name: 'Cancel', exact: true })).toBeVisible()
    realtime.send({ type: 'operation-updated', operation: task('repeat', 'completed', update + 1) })
    await expect(panel.getByRole('button', { name: 'Cancel', exact: true })).toHaveCount(0)
    await expect(taskRow(history, 'Upload repeat.txt')).toBeVisible()
    await expect(page.getByText('Upload complete', { exact: true })).toBeVisible()
    await page.clock.fastForward(3_000)
    await expect(page.getByText('Upload complete', { exact: true })).toHaveCount(0)
  }
})

test('completed copy tasks still ignore newer active messages', async ({ page }) => {
  const realtime = await taskFolder(page)
  await page.route('**/api/fs/operations', route => route.fulfill({ json: { operations: [{ ...task('copy', 'completed'), kind: 'copy' }] } }))
  await page.goto('/#path=%2Fdocs')
  const history = await openTaskHistory(page)
  await expect(taskRow(history, 'Copy copy.txt')).toBeVisible()
  realtime.send({ type: 'operation-updated', operation: { ...task('copy', 'running', 2), kind: 'copy' } })
  await expect(taskRow(history, 'Copy copy.txt')).toBeVisible()
  await expect(page.getByRole('button', { name: 'Collapse Active (1)', exact: true })).toHaveCount(0)
})
