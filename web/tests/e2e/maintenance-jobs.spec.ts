import { expect, test } from '@playwright/test'
import { openJobs, taskRow } from './task-views'
import { featureFixture } from './feature-fixture'

test('shares the Actions button position across tabs on a narrow screen', async ({ page }) => {
  await page.setViewportSize({ width: 360, height: 720 })
  await page.route('**/api/fs/jobs/managed-sizes', route => route.fulfill({ json: { enabled: true, roots: ['/Files/media'] } }))
  await page.goto('/')
  const dialog = await openJobs(page)
  const actions = dialog.getByRole('button', { name: 'Actions', exact: true })
  const folderSizes = dialog.getByRole('button', { name: 'Folder sizes', exact: true })
  await expect(folderSizes).toBeVisible()

  await actions.click()
  const position = await actions.boundingBox()
  expect(position).not.toBeNull()
  await expect(page.getByRole('menuitem', { name: 'Generate video thumbnails…', exact: true })).toBeVisible()
  await expect(page.getByRole('menuitem', { name: 'Clear history', exact: true })).toBeVisible()
  await page.keyboard.press('Escape')

  await dialog.getByRole('button', { name: 'Task history', exact: true }).click()
  expect(await actions.boundingBox()).toEqual(position)
  await actions.click()
  await expect(page.getByRole('menuitem', { name: 'Clear task history', exact: true })).toBeVisible()
  await page.keyboard.press('Escape')

  await folderSizes.click()
  expect(await actions.boundingBox()).toEqual(position)
  await actions.click()
  await page.getByRole('menuitem', { name: 'Folder size settings…', exact: true }).click()
  const settings = page.getByRole('dialog', { name: 'Settings', exact: true })
  await expect(settings.getByRole('heading', { name: 'Folder sizes', exact: true })).toBeFocused()
  await settings.getByRole('button', { name: 'Cancel', exact: true }).click()
  await expect(folderSizes).toHaveAttribute('aria-pressed', 'true')
  await expect(actions).toBeFocused()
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
  const actions = jobs.getByRole('button', { name: 'Actions', exact: true })
  const generate = page.getByRole('menuitem', { name: 'Generate video thumbnails…', exact: true })
  await actions.click()
  await generate.click()
  const picker = page.getByRole('dialog', { name: 'Generate video thumbnails', exact: true })
  await expect(picker).toBeVisible()
  await picker.getByRole('button', { name: 'Cancel', exact: true }).click()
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

test('looks up a managed child and returns to its refresh job', async ({ page }) => {
  await page.setViewportSize({ width: 360, height: 720 })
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
  const search = jobs.getByRole('searchbox', { name: 'Search tasks and jobs' })
  await search.fill('another folder')
  await jobs.getByLabel('Filter by status').selectOption('completed')
  const folderSizesTab = jobs.getByRole('button', { name: 'Folder sizes', exact: true })
  await folderSizesTab.click()
  const panel = jobs.getByRole('region', { name: 'Managed folder sizes' })
  await expect(panel.getByRole('switch', { name: 'Automatically refresh folder sizes' })).toHaveCount(0)
  await panel.getByRole('searchbox', { name: 'Folder path' }).fill('/Files/media/TV')
  await panel.getByRole('button', { name: 'Look up' }).click()
  const status = panel.getByRole('article', { name: 'Folder refresh status' })
  await expect(panel.getByRole('heading', { name: '/Files/media/TV' })).toBeVisible()
  await expect(panel.getByRole('region', { name: 'Tracked folders' })).toBeHidden()
  await expect(status).toContainText('Up to date', { timeout: 3000 })
  await expect(status).toContainText('2 KiB')
  await jobs.getByRole('button', { name: 'Close', exact: true }).click()
  await openJobs(page)
  await expect(search).toHaveValue('another folder')
  await folderSizesTab.click()
  await expect(panel.getByRole('heading', { name: '/Files/media/TV' })).toBeVisible()
  await status.getByRole('button', { name: 'View refresh job' }).click()
  await expect(jobs.getByRole('article')).toContainText('124 directories updated')
  await jobs.getByRole('button', { name: 'Back to results' }).click()
  await expect(search).toHaveValue('another folder')
  await expect(jobs.getByLabel('Filter by status')).toHaveValue('completed')
  await folderSizesTab.click()
  await panel.getByRole('button', { name: 'Back to results' }).click()
  await expect(panel.getByRole('region', { name: 'Tracked folders' })).toBeVisible()
  await panel.getByRole('button', { name: '/Files/media', exact: true }).click()
  await expect(panel.getByRole('button', { name: 'Stop refreshing' })).toBeVisible()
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
