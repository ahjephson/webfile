import { openJobs, openTaskHistory, selectTask, taskRow } from './task-views'
import { expect, test } from '@playwright/test'
import { featureFixture } from './feature-fixture'

const testUploadRecovery = (discard: boolean) => test(discard ? 'discarding a mismatched partial upload lets a new file start from zero' : 'resuming a partial upload verifies the original file before appending', async ({ page }) => {
  const fixture = await featureFixture(page, 'verified-upload')
  const { csrf_token } = await (await page.request.get('/api/session')).json()
  const headers = { 'X-WebFile-CSRF': csrf_token }
  const file = { name: `resume-${fixture.path.split('-').at(-1)}.txt`, size: 8, last_modified: 123456789 }
  const attempt_id = '12345678901234567890123456789012'
  const init = await page.request.post('/api/fs/uploads/init', { headers, data: { dir: fixture.path, ...file, attempt_id } })
  expect(init.ok()).toBe(true)
  const { upload, operation } = await init.json()
  const chunk = await page.request.put(`/api/fs/uploads/chunk?id=${upload.id}&offset=0&attempt_id=${attempt_id}`, {
    headers: { ...headers, 'Content-Type': 'application/octet-stream' }, data: Buffer.from('ABCD'),
  })
  expect(chunk.ok()).toBe(true)
  const interrupted = await page.request.post('/api/fs/uploads/failure', { headers, data: { id: operation.id, attempt_id } })
  expect(interrupted.ok()).toBe(true)

  await page.goto(`/#path=${encodeURIComponent(fixture.path)}`)
  await expect(page).toHaveURL(new RegExp(`${encodeURIComponent(fixture.path.split('/').at(-1)!)}$`))
  const select = async (content: string) => page.locator('input[type=file]').evaluate((input: HTMLInputElement, payload) => {
    const transfer = new DataTransfer()
    transfer.items.add(new File([payload.content], payload.name, { lastModified: payload.last_modified }))
    input.files = transfer.files
    input.dispatchEvent(new Event('change', { bubbles: true }))
  }, { ...file, content })
  const responseAtOffset = (offset: string) => page.waitForResponse(response => response.url().includes('/uploads/chunk?') && new URL(response.url()).searchParams.get('offset') === offset)
  const rejected = responseAtOffset('4')
  await select('DCBAEFGH')
  expect((await rejected).status()).toBe(409)
  await expect(page.getByText('The selected file does not match the partial upload.', { exact: false })).toBeVisible()
  expect(await fixture.exists(`${fixture.path}/${file.name}`)).toBe(false)

  if (discard) {
    const history = await openTaskHistory(page)
    const failed = await selectTask(history, `Upload ${file.name}`)
    await failed.getByRole('button', { name: 'Discard partial upload', exact: true }).click()
    const confirmation = page.getByRole('alertdialog', { name: 'Discard partial upload' })
    await confirmation.getByRole('button', { name: 'Discard partial upload', exact: true }).click()
    await expect(failed).toHaveCount(0)
  }
  const accepted = responseAtOffset(discard ? '0' : '4')
  const content = discard ? 'DCBAEFGH' : 'ABCDEFGH'
  await select(content)
  expect((await accepted).ok()).toBe(true)
  expect(await fixture.read(`${fixture.path}/${file.name}`)).toBe(content)
})

testUploadRecovery(false)
testUploadRecovery(true)

test('queued task actions stay in More actions while another task runs', async ({ page }) => {
  const move = {
    id: 'queued-move', kind: 'move', sources: ['/docs/report.txt'], destination: '/archive',
    state: 'queued', phase: 'queued', queue_position: 1, paused: false, cancellable: true,
    progress_done: 0, progress_total: 0, bytes_done: 0, bytes_total: 0,
    items_done: 0, items_total: 0, started_at: '2026-01-01T00:00:00Z', updated_at: '2026-01-01T00:00:00Z',
  }
  const copy = { ...move, id: 'active-copy', kind: 'copy', sources: ['/photos/photo.jpg'], state: 'running', phase: 'copying', queue_position: 0 }
  await page.route('**/api/fs/dir**', route => route.fulfill({ json: { path: '/', entries: [] } }))
  await page.route('**/api/fs/operations', route => route.fulfill({ json: { operations: [copy, move] } }))
  await page.route('**/api/fs/operations/queued-move/start', route => {
    expect(route.request().method()).toBe('POST')
    Object.assign(move, { state: 'running', phase: 'running', queue_position: 0, updated_at: '2026-01-01T00:00:01Z' })
    return route.fulfill({ json: move })
  })
  await page.goto('/')
  await page.getByRole('button', { name: 'Open tasks', exact: true }).click()
  const drawer = page.getByRole('complementary')
  const task = drawer.getByRole('article').filter({ hasText: 'Move report.txt' })
  await expect(drawer.getByRole('article').filter({ hasText: 'Copy photo.jpg' })).toHaveAttribute('data-task-state', 'running')
  await expect(task).toHaveAttribute('data-task-state', 'queued')
  await expect(task.getByText('Queue position 1', { exact: true })).toBeVisible()
  await expect(task.getByRole('button', { name: 'Move Move report.txt up', exact: true })).toBeVisible()
  await expect(task.getByRole('button', { name: 'Move Move report.txt down', exact: true })).toBeVisible()
  await expect(task.getByRole('button', { name: 'Cancel', exact: true })).toBeVisible()
  await expect(task.getByRole('button', { name: /Start now|Hold/ })).toHaveCount(0)
  const more = task.getByRole('button', { name: 'More actions for Move report.txt', exact: true })
  const menu = page.getByRole('menu', { name: 'More task actions' })
  await more.press('Enter')
  await expect(more).toHaveAttribute('aria-expanded', 'true')
  await expect(menu.getByRole('menuitem', { name: 'Hold', exact: true })).toBeVisible()
  await menu.press('Escape')
  await expect(menu).toBeHidden()
  await expect(drawer).toBeVisible()
  await expect(more).toBeFocused()
  await more.click()
  await menu.getByRole('menuitem', { name: 'Start now', exact: true }).click()
  await expect(task).toHaveAttribute('data-task-state', 'running')
  await expect(task.getByRole('button', { name: 'Pause Move report.txt', exact: true })).toBeVisible()
})

test('folder-size jobs show controls for their current state in Jobs', async ({ page }) => {
  const task = {
    kind: 'calculate_size', cancellable: true, paused: false, progress_done: 0, progress_total: 0,
    bytes_done: 0, bytes_total: 0, items_done: 0, items_total: 0,
    started_at: '2026-01-01T00:00:00Z', updated_at: '2026-01-01T00:00:00Z',
  }
  await page.route('**/api/fs/operations', route => route.fulfill({ json: { operations: [
    { ...task, id: 'running-size', sources: ['/scanning'], state: 'running', phase: 'scanning' },
    { ...task, id: 'queued-size', sources: ['/waiting'], state: 'queued', phase: 'queued', queue_position: 1 },
  ] } }))
  await page.goto('/')
  await page.getByRole('button', { name: 'Open tasks', exact: true }).click()
  const drawer = page.getByRole('complementary')
  await expect(drawer.getByRole('article')).toHaveCount(0)
  await drawer.getByRole('button', { name: 'Close', exact: true }).click()
  await expect(page.getByRole('button', { name: 'Jobs (2 active or queued)' })).toBeVisible()
  const jobs = await openJobs(page)
  const running = await selectTask(jobs, 'Calculate size scanning')
  await expect(running.getByRole('button', { name: 'Cancel', exact: true })).toBeVisible()
  await expect(running.getByRole('button', { name: 'Pause', exact: true })).toBeVisible()
  const queued = await selectTask(jobs, 'Calculate size waiting')
  await expect(queued.getByRole('button', { name: 'Cancel', exact: true })).toBeVisible()
  await expect(queued.getByRole('button', { name: 'Start now', exact: true })).toBeVisible()
  await expect(queued.getByRole('button', { name: 'Pause', exact: true })).toHaveCount(0)
  await expect(queued.getByRole('button', { name: 'Hold', exact: true })).toHaveCount(0)
})

test('queued holds and running pauses persist after reload', async ({ page }) => {
  let revision = 0
  const kinds = ['copy', 'move', 'delete', 'extract', 'archive', 'upload']
  const tasks = kinds.map((kind, index) => ({
    id: `pause-${kind}`, kind, sources: [`/${kind}.bin`], destination: '/target',
    state: index % 2 ? 'queued' : 'running', phase: 'running', paused: false, cancellable: true,
    progress_done: 30, progress_total: 100, bytes_done: 30, bytes_total: 100,
    items_done: 0, items_total: 1, queue_position: index + 1,
    started_at: '2026-01-01T00:00:00Z', updated_at: '2026-01-01T00:00:00Z',
  }))
  await page.route('**/api/fs/dir**', route => route.fulfill({ json: { path: '/', entries: [] } }))
  await page.route('**/api/fs/operations', route => route.fulfill({ json: { operations: tasks } }))
  await page.route(/\/api\/fs\/operations\/pause-[^/]+\/(pause|resume)$/, route => {
    const parts = new URL(route.request().url()).pathname.split('/')
    const task = tasks.find(item => item.id === parts.at(-2))!
    task.paused = parts.at(-1) === 'pause'
    task.updated_at = new Date(Date.UTC(2026, 0, 1, 0, 0, ++revision)).toISOString()
    return route.fulfill({ json: task })
  })
  await page.route('**/api/fs/thumbnails/jobs', route => route.fulfill({ json: { jobs: [{
    id: 'video-job', path: '/movie.mp4', name: 'movie.mp4', state: 'generating', updated_at: '2026-01-01T00:00:00Z',
  }] } }))
  await page.goto('/')
  await page.getByRole('button', { name: 'Open tasks', exact: true }).click()
  const drawer = page.getByRole('complementary')
  const menu = page.getByRole('menu', { name: 'More task actions' })
  for (const { kind, state } of tasks) {
    const label = `${kind[0]!.toUpperCase()}${kind.slice(1)} ${kind}.bin`
    const queued = state === 'queued'
    const card = drawer.getByRole('article').filter({ hasText: label })
    if (queued) {
      await card.getByRole('button', { name: `More actions for ${label}`, exact: true }).click()
      await menu.getByRole('menuitem', { name: 'Hold', exact: true }).click()
    } else {
      await card.getByRole('button', { name: `Pause ${label}`, exact: true }).click()
    }
    await expect(card).toHaveAttribute('data-task-state', queued ? 'held' : 'paused')
    await expect(card.getByText(queued ? 'held' : 'paused', { exact: true }).first()).toBeVisible()
  }
  await expect(drawer.getByText('movie.mp4')).toHaveCount(0)
  await page.reload()
  await page.getByRole('button', { name: 'Open tasks', exact: true }).click()
  for (const { kind, state } of tasks) {
    const label = `${kind[0]!.toUpperCase()}${kind.slice(1)} ${kind}.bin`
    const queued = state === 'queued'
    const card = drawer.getByRole('article').filter({ hasText: label })
    await expect(card).toHaveAttribute('data-task-state', queued ? 'held' : 'paused')
    if (queued) {
      await card.getByRole('button', { name: `More actions for ${label}`, exact: true }).click()
      await expect(menu.getByRole('menuitem', { name: 'Start now', exact: true })).toHaveCount(0)
      await menu.getByRole('menuitem', { name: 'Release hold', exact: true }).click()
      await expect(card).toHaveAttribute('data-task-state', 'queued')
    } else {
      await card.getByRole('button', { name: `Resume ${label}`, exact: true }).click()
      await expect(card.getByRole('button', { name: `Pause ${label}`, exact: true })).toBeVisible()
    }
  }
})

for (const cancel of [false, true]) {
  test(`a paused upload ${cancel ? 'can be cancelled' : 'resumes from its existing chunk offset'}`, async ({ page }) => {
    await page.clock.install()
    const fixture = await featureFixture(page, 'pause-upload')
    let release = () => {}
    const hold = new Promise<void>(resolve => { release = resolve })
    let held = false
    let lastChunkRequests = 0
    await page.route('**/api/fs/uploads/chunk?**', async route => {
      if (new URL(route.request().url()).searchParams.get('offset') === String(8 * 1024 * 1024)) {
        lastChunkRequests++
        if (!held) { held = true; await hold }
      }
      await route.continue().catch(() => {})
    })
    await page.goto(`/#path=${encodeURIComponent(fixture.path)}`)
    await page.locator('input[type=file]').setInputFiles({ name: 'paused.bin', mimeType: 'application/octet-stream', buffer: Buffer.alloc(9 * 1024 * 1024, 7) })
    await expect.poll(() => held).toBe(true)
    await page.getByRole('button', { name: 'Open tasks', exact: true }).click()
    const task = page.getByRole('complementary').getByRole('article').filter({ hasText: 'Upload paused.bin' }).filter({ hasText: fixture.path })
    await task.getByRole('button', { name: 'Pause Upload paused.bin', exact: true }).click()
    await expect(task).toHaveAttribute('data-task-state', 'paused')
    const pausedChunk = page.waitForResponse(response => response.url().includes('/api/fs/uploads/chunk?') &&
      new URL(response.url()).searchParams.get('offset') === String(8 * 1024 * 1024))
    release()
    expect((await (await pausedChunk).json()).code).toBe('operation_paused')
    // Let the browser observe the paused response and reconcile without sending another chunk.
    await page.clock.fastForward(1300)
    expect(lastChunkRequests).toBe(1)
    expect(await fixture.exists(`${fixture.path}/paused.bin`)).toBe(false)
    if (cancel) {
      await task.getByRole('button', { name: 'Cancel', exact: true }).click()
      await page.getByRole('alertdialog').getByRole('button', { name: 'Cancel task', exact: true }).click()
      const history = await openTaskHistory(page)
      await expect(taskRow(history, 'Upload paused.bin').filter({ hasText: fixture.path }).locator('[data-task-status]')).toHaveText('cancelled')
      expect(await fixture.exists(`${fixture.path}/paused.bin`)).toBe(false)
    } else {
      await task.getByRole('button', { name: 'Resume Upload paused.bin', exact: true }).click()
      const history = await openTaskHistory(page)
      await expect(taskRow(history, 'Upload paused.bin').filter({ hasText: fixture.path }).locator('[data-task-status]')).toHaveText('completed', { timeout: 15000 })
      expect(lastChunkRequests).toBe(2)
      const listing = await (await page.request.get(`/api/fs/dir?path=${encodeURIComponent(fixture.path)}`)).json()
      expect(listing.entries.find((entry: { name: string }) => entry.name === 'paused.bin').size).toBe(9 * 1024 * 1024)
    }
  })
}
