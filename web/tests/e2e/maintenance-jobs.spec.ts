import { expect, test } from '@playwright/test'
import { openJobs, selectTask, taskRow } from './task-views'
import { featureFixture } from './feature-fixture'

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
  await jobs.getByRole('button', { name: 'Generate video thumbnails…', exact: true }).click()
  const picker = page.getByRole('dialog', { name: 'Generate video thumbnails', exact: true })
  await expect(picker).toBeVisible()
  await picker.getByRole('button', { name: 'media', exact: true }).click()
  await picker.getByRole('button', { name: 'Queue scan' }).click()
  await expect(picker).toBeHidden()
  await expect(taskRow(jobs, 'Generate video thumbnails media')).toBeVisible()
  await expect(jobs.getByRole('article')).toContainText('Looking for videos')
  expect(submitted).toBe(child)
})

test('looks up a managed child and returns to its refresh job', async ({ page }) => {
  const time = new Date().toISOString()
  const job = { id: 'refresh', kind: 'refresh_folder_sizes', sources: ['/Files/media'],
    state: 'running', message: '124 directories updated', updated_at: time, started_at: time, cancellable: true }
  await page.route('**/api/fs/operations', route => route.fulfill({ json: { operations: [job] } }))
  await page.route('**/api/fs/jobs/managed-sizes**', route => {
    const path = new URL(route.request().url()).searchParams.get('path')
    if (path) return route.fulfill({ json: {
      path, root: '/Files/media', status: 'up_to_date', size: 2048, calculated_at: time, job_id: 'refresh',
    } })
    return route.fulfill({ json: { enabled: true, roots: ['/Files/media'] } })
  })
  await page.goto('/')
  const jobs = await openJobs(page)
  await jobs.getByRole('button', { name: 'Managed folder sizes', exact: true }).click()
  const panel = jobs.getByRole('region', { name: 'Managed folder sizes' })
  await expect(panel.getByRole('switch', { name: 'Automatically refresh folder sizes' })).toBeChecked()
  await panel.getByRole('searchbox', { name: 'Folder path' }).fill('/Files/media/TV')
  await panel.getByRole('button', { name: 'Look up' }).click()
  const status = panel.getByRole('article', { name: 'Folder refresh status' })
  await expect(status).toContainText('/Files/media/TV')
  await expect(status).toContainText('Up to date')
  await expect(status).toContainText('2 KiB')
  await jobs.getByRole('button', { name: 'Close', exact: true }).click()
  await openJobs(page)
  await expect(status).toContainText('/Files/media/TV')
  await status.getByRole('button', { name: 'View refresh job' }).click()
  const details = await selectTask(jobs, 'Refresh folder sizes media')
  await expect(details).toContainText('124 directories updated')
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
