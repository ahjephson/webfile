import { expect, test, type Page, type WebSocketRoute } from '@playwright/test'
import { featureFixture } from './feature-fixture'

async function enterSearchQuery(page: Page, value: string) {
  const input = page.getByRole('textbox', { name: 'Search filenames' })
  // A real click waits for the opening modal to receive input before filling.
  await input.click()
  await expect(input).toBeFocused()
  await input.fill(value)
  await expect(input).toHaveValue(value)
}

for (const olderResult of ['success', 'error'] as const) {
  test(`Show in folder waits for the newest listing after an older ${olderResult}`, async ({ page }) => {
    const entry = { name: 'report.txt', path: '/Files/nested/report.txt', is_dir: false, size: 12, modified: '2000-01-01T00:00:00Z', mode: '-rw-r--r--' }
    let releaseOlder!: () => void
    let releaseNewer!: () => void
    const older = new Promise<void>(resolve => { releaseOlder = resolve })
    const newer = new Promise<void>(resolve => { releaseNewer = resolve })
    let targetReads = 0
    await page.route('**/api/preferences', route => route.fulfill({ json: { view_mode: 'list' } }))
    await page.route('**/api/fs/dir**', async route => {
      const path = new URL(route.request().url()).searchParams.get('path')
      if (path === '/Files/nested') {
        const read = ++targetReads
        await (read === 1 ? older : newer)
        if (read === 1 && olderResult === 'error') return route.fulfill({ status: 500, json: { error: 'superseded listing failed' } })
        return route.fulfill({ json: { path, entries: [entry] } })
      }
      await route.fulfill({ json: { path, entries: [{ name: 'nested', path: '/Files/nested', is_dir: true, size: 0, modified: entry.modified, mode: 'drwxr-xr-x' }] } })
    })
    await page.route('**/api/fs/search', route => route.fulfill({
      contentType: 'application/x-ndjson',
      body: [JSON.stringify({ entry, scanned: 1, skipped: 0 }), JSON.stringify({ done: true, scanned: 1, skipped: 0 })].join('\n') + '\n',
    }))
    await page.goto('/#path=%2FFiles')
    await expect(page).toHaveURL(/#path=%2FFiles$/)
    await page.getByRole('button', { name: 'Show selection controls', exact: true }).click()
    await page.getByRole('button', { name: 'Search beneath this folder', exact: true }).click()
    await enterSearchQuery(page, 'report')
    await page.getByRole('button', { name: 'Search', exact: true }).click()
    await expect(page.getByRole('status')).toContainText('Search complete')
    await page.locator('[data-file-entry]').filter({ hasText: 'report.txt' }).click({ button: 'right' })
    await page.getByRole('menuitem', { name: 'Show in folder', exact: true }).click()
    await expect.poll(() => targetReads).toBe(2)
    const olderResponse = page.waitForResponse(response => new URL(response.url()).searchParams.get('path') === '/Files/nested')
    releaseOlder()
    await olderResponse
    releaseNewer()
    await expect(page.getByRole('button', { name: 'Unselect report.txt', exact: true })).toHaveAttribute('aria-pressed', 'true')
    await expect(page.getByText('This search result is no longer available', { exact: true })).toHaveCount(0)
    await expect(page.getByText('superseded listing failed', { exact: true })).toHaveCount(0)
  })
}

test('recursive search finds files beneath folders and locates the selected result', async ({ page }) => {
  const fixture = await featureFixture(page, 'search')
  await fixture.mkdir(`${fixture.path}/nested`)
  await fixture.write(`${fixture.path}/nested/Report.TXT`, 'fixture report')
  await page.goto(`/?fixture=${encodeURIComponent(fixture.path)}#path=${encodeURIComponent(fixture.path)}`)
  await expect(page.getByRole('button', { name: fixture.path.split('/').pop()!, exact: true })).toBeVisible()
  await page.getByRole('button', { name: 'Show selection controls', exact: true }).click()
  await page.getByRole('button', { name: 'Search beneath this folder', exact: true }).click()
  await enterSearchQuery(page, '*.txt')
  await page.getByLabel('Wildcards (* and ?)').check()
  await page.getByRole('button', { name: 'Search', exact: true }).click()
  await expect(page.getByRole('status')).toContainText('Search complete')
  await expect(page.getByRole('dialog')).toHaveCount(0)
  await expect(page.getByRole('heading', { name: 'Search results for “*.txt”' })).toBeVisible()
  await page.getByRole('button', { name: 'List view', exact: true }).click()
  const row = page.locator('[data-file-entry]').filter({ hasText: 'Report.TXT' })
  await expect(row).toHaveCount(1)
  await expect(row).toContainText(`${fixture.path}/nested`)
  await page.getByRole('button', { name: 'Grid view', exact: true }).click()
  await expect(row.locator('[data-result-location]')).toContainText(`${fixture.path}/nested`)
  await row.click({ button: 'right' })
  await page.getByRole('menuitem', { name: 'Show in folder', exact: true }).click()
  await expect(page.getByRole('heading', { name: 'Search results for “*.txt”' })).toHaveCount(0)
  await expect(page.getByRole('button', { name: 'Unselect Report.TXT', exact: true })).toHaveAttribute('aria-pressed', 'true')
  await page.getByRole('button', { name: 'Open filter', exact: true }).click()
  await page.getByRole('textbox', { name: 'Filter this folder' }).fill('absent')
  await expect(page.getByText('No matching files')).toBeVisible()
})

test('folder search uses Back and Forward while Find stays out of browser history', async ({ page }) => {
  const fixture = await featureFixture(page, 'search-history')
  await fixture.mkdir(`${fixture.path}/nested`)
  await fixture.write(`${fixture.path}/nested/Report.TXT`, 'fixture report')
  await page.goto(`/?fixture=${encodeURIComponent(fixture.path)}#path=${encodeURIComponent(fixture.path)}`)
  const folderRow = page.locator('[data-file-entry]').filter({ hasText: 'nested' })
  await expect(folderRow).toBeVisible()
  const folderUrl = page.url()
  const folderHistoryLength = await page.evaluate(() => history.length)
  await page.getByRole('button', { name: 'Open filter', exact: true }).click()
  await page.getByRole('textbox', { name: 'Filter this folder' }).fill('absent')
  await expect(page.getByText('No matching files')).toBeVisible()
  await expect(page).toHaveURL(folderUrl)
  expect(await page.evaluate(() => history.length)).toBe(folderHistoryLength)
  await page.getByRole('textbox', { name: 'Filter this folder' }).press('Escape')

  await page.getByRole('button', { name: 'Search beneath this folder', exact: true }).click()
  await enterSearchQuery(page, 'report')
  await page.getByRole('button', { name: 'Search', exact: true }).click()
  await expect(page.getByRole('heading', { name: 'Search results for “report”' })).toBeVisible()
  await page.getByRole('button', { name: 'Refine search', exact: true }).click()
  await enterSearchQuery(page, '*.TXT')
  await page.getByLabel('Wildcards (* and ?)').check()
  await page.getByLabel('Match case').check()
  await page.getByRole('button', { name: 'Search', exact: true }).click()
  const result = page.locator('[data-file-entry]').filter({ hasText: 'Report.TXT' })
  await expect(result).toBeVisible()
  const searchUrl = page.url()
  expect(await page.evaluate(() => history.length)).toBe(folderHistoryLength + 1)

  await page.goBack()
  await expect(page).toHaveURL(folderUrl)
  await expect(folderRow).toBeVisible()
  await expect(result).toHaveCount(0)
  await page.goForward()
  await expect(page).toHaveURL(searchUrl)
  await expect(result).toBeVisible()
  await page.reload()
  await expect(page.getByRole('heading', { name: 'Search results for “*.TXT”' })).toBeVisible()
  await expect(result).toBeVisible()
  await page.getByRole('button', { name: 'Back to folder', exact: true }).click()
  await expect(page).toHaveURL(folderUrl)
  await expect(folderRow).toBeVisible()
})

test('search reports truncation and remains usable in a narrow viewport', async ({ page }) => {
  await page.route('**/api/fs/search', route => route.fulfill({
    contentType: 'application/x-ndjson', body: JSON.stringify({ scanned: 100000, skipped: 3, truncated: true, done: true }) + '\n',
  }))
  await page.setViewportSize({ width: 390, height: 844 })
  await page.goto('/')
  await page.getByRole('button', { name: 'More folder actions', exact: true }).click()
  await page.getByRole('menuitem', { name: 'Search beneath this folder', exact: true }).click()
  await enterSearchQuery(page, 'report')
  const box = await page.getByRole('dialog').boundingBox()
  expect(box!.width).toBeLessThanOrEqual(390)
  await page.getByRole('button', { name: 'Search', exact: true }).click()
  await expect(page.getByRole('status')).toContainText('Partial results')
  await expect(page.getByRole('status')).toContainText('3 inaccessible or unavailable')
  await expect(page.getByRole('dialog')).toHaveCount(0)
  await expect(page.getByRole('button', { name: 'Back to folder', exact: true })).toBeVisible()
  await page.getByRole('button', { name: 'Refine search', exact: true }).click()
  await expect(page.getByRole('textbox', { name: 'Search filenames' })).toHaveValue('report')
  await page.getByRole('dialog').getByRole('button', { name: 'Close', exact: true }).last().click()
  await page.getByRole('button', { name: 'Back to folder', exact: true }).click()
  await expect(page.getByRole('region', { name: 'Search results', exact: true })).toHaveCount(0)
})

test('renaming a nested search result preserves its folder and refreshes results', async ({ page }) => {
  const fixture = await featureFixture(page, 'search-rename')
  await fixture.mkdir(`${fixture.path}/nested`)
  const original = `${fixture.path}/nested/report.txt`
  const renamed = `${fixture.path}/nested/report-renamed.txt`
  await fixture.write(original, 'search rename content')
  await page.goto(`/?fixture=${encodeURIComponent(fixture.path)}#path=${encodeURIComponent(fixture.path)}`)
  await expect(page.getByRole('button', { name: fixture.path.split('/').pop()!, exact: true })).toBeVisible()
  await page.getByRole('button', { name: 'Search beneath this folder', exact: true }).click()
  await enterSearchQuery(page, 'report')
  await page.getByRole('button', { name: 'Search', exact: true }).click()
  await expect(page.getByRole('status')).toContainText('Search complete')
  await page.getByRole('button', { name: 'List view', exact: true }).click()
  await page.locator('[data-file-entry]').filter({ hasText: 'report.txt' }).click({ button: 'right' })
  await page.getByRole('menuitem', { name: 'Rename…', exact: true }).click()
  await page.getByRole('dialog').getByRole('textbox').fill('report-renamed.txt')
  await page.getByRole('dialog').getByRole('button', { name: 'Rename', exact: true }).click()
  const row = page.locator('[data-file-entry]').filter({ hasText: 'report-renamed.txt' })
  await expect(row).toHaveCount(1)
  await expect(row.locator('[data-result-location]')).toHaveText(`${fixture.path}/nested`)
  expect(await fixture.read(renamed)).toBe('search rename content')
  expect(await fixture.exists(original)).toBe(false)
  expect(await fixture.exists(`${fixture.path}/report-renamed.txt`)).toBe(false)
})

test('extracting all archives from search uses each archive’s folder and supports a shared destination', async ({ page }) => {
  const fixture = await featureFixture(page, 'search-extraction')
  const source = `${fixture.path}/source`
  const parents = [`${fixture.path}/first`, `${fixture.path}/second`]
  await fixture.mkdir(source)
  const { csrf_token } = await (await page.request.get('/api/session')).json()
  const headers = { 'X-WebFile-CSRF': csrf_token }
  for (const [index, folder] of parents.entries()) {
    await fixture.mkdir(folder)
    const file = `content-${index}.txt`
    const input = `${source}/${file}`
    const destination = `${folder}/report.zip`
    await fixture.write(input, file)
    const response = await page.request.post('/api/fs/operations', {
      headers, data: { kind: 'compress', sources: [input], destination, compression: { format: 'zip' } },
    })
    expect(response.status()).toBe(202)
    const { id } = await response.json()
    await expect.poll(async () => {
      const { operations } = await (await page.request.get(`/api/fs/operations?id=${id}`)).json()
      return operations[0]?.state
    }).toBe('completed')
  }
  await page.route('**/api/preferences', route => route.fulfill({ json: { view_mode: 'list', extract_delete_archive: false } }))
  await page.setViewportSize({ width: 1180, height: 800 })
  await page.goto(`/#path=${encodeURIComponent(fixture.path)}`)
  await page.getByRole('button', { name: 'Search beneath this folder', exact: true }).click()
  await enterSearchQuery(page, '.zip')
  await page.getByRole('button', { name: 'Search', exact: true }).click()
  await expect(page.getByRole('status')).toContainText('Search complete')
  const rows = page.locator('[data-file-entry]')
  await expect(rows).toHaveCount(2)
  const selectAll = async () => {
    await rows.first().click()
    await page.getByRole('button', { name: 'Select all', exact: true }).click()
    await page.getByRole('button', { name: 'Actions', exact: true }).click()
  }
  await selectAll()
  await page.getByRole('menuitem', { name: 'Extract 2 archives…', exact: true }).click()
  const dialog = page.getByRole('dialog', { name: 'Extract 2 archives', exact: true })
  const folders = dialog.getByRole('region', { name: 'Extraction folders' }).getByRole('listitem')
  await expect(dialog.getByRole('radio', { name: 'Beside each archive' })).toBeChecked()
  await expect(folders).toHaveCount(parents.length)
  for (const folder of parents) {
    await expect(folders.filter({ hasText: `${folder}/report` })).toBeVisible()
  }

  await dialog.getByRole('radio', { name: 'One destination folder' }).check()
  await dialog.getByRole('textbox', { name: 'Destination folder', exact: true }).fill(source)
  await expect(folders).toHaveText([`${source}/report`, `${source}/report`])
  await page.keyboard.press('Escape')
  await expect(dialog).toBeHidden()

  await selectAll()
  await page.getByRole('menuitem', { name: 'Extract 2 archives…', exact: true }).click()
  await expect(dialog.getByRole('button', { name: 'Extract', exact: true })).toBeFocused()
  await page.keyboard.press('Enter')
  await expect(dialog).toBeHidden()
  for (const [index, folder] of parents.entries()) {
    await expect.poll(() => fixture.exists(`${folder}/report/content-${index}.txt`)).toBe(true)
  }
  expect(await fixture.exists(`${fixture.path}/report/content-0.txt`)).toBe(false)

  await selectAll()
  await page.getByRole('menuitem', { name: 'Extract beside each archive', exact: true }).click()
  for (const [index, folder] of parents.entries()) {
    await expect.poll(() => fixture.exists(`${folder}/content-${index}.txt`)).toBe(true)
  }
})

test('search results distinguish duplicate names and retain normal sorting and selection', async ({ page }) => {
  await page.route('**/api/preferences', route => route.fulfill({ json: { view_mode: 'list' } }))
  const entries = ['a', 'b'].map((folder, index) => ({ name: 'report.txt', path: `/Files/${folder}/report.txt`, is_dir: false, size: index + 1, modified: '2000-01-01T00:00:00Z', mode: '-rw-r--r--' }))
  await page.route('**/api/fs/search', route => route.fulfill({ contentType: 'application/x-ndjson', body: [...entries.map(entry => ({ entry, scanned: 2, skipped: 0 })), { done: true, scanned: 2, skipped: 0 }].map(update => JSON.stringify(update)).join('\n') + '\n' }))
  await page.goto('/')
  await page.getByRole('button', { name: 'Search beneath this folder', exact: true }).click()
  await enterSearchQuery(page, 'report')
  await page.getByRole('button', { name: 'Search', exact: true }).click()
  await expect(page.getByRole('status')).toContainText('Search complete')
  const rows = page.locator('[data-file-entry]')
  await expect(rows).toHaveCount(2)
  await expect(rows.nth(0).locator('[data-result-location]')).toHaveText('/Files/a')
  await expect(rows.nth(1).locator('[data-result-location]')).toHaveText('/Files/b')
  await rows.nth(0).click()
  await rows.nth(1).click({ modifiers: ['Shift'] })
  await expect(page.locator('[data-selection-toolbar]')).toContainText('2 selected')
  await page.getByRole('button', { name: 'Sort by Size', exact: true }).click()
  await page.getByRole('button', { name: 'Sort by Size', exact: true }).click()
  await expect(rows.nth(0).locator('[data-result-location]')).toHaveText('/Files/b')
  await expect(page.locator('[data-selection-toolbar]')).toContainText('2 selected')
  await page.getByRole('button', { name: 'Open filter', exact: true }).click()
  await page.getByRole('textbox', { name: 'Filter search results' }).fill('absent')
  await expect(page.getByText('No matching files')).toBeVisible()
})

test('publishing a deferred rollup refreshes only the changed search results', async ({ page }) => {
  let socket: WebSocketRoute | undefined
  await page.routeWebSocket('**/api/fs/ws', connection => { socket = connection })
  await page.route('**/api/preferences', route => route.fulfill({ json: { view_mode: 'list' } }))
  const results = ['Media', 'Media backup'].map(name => ({
    name, path: `/Files/${name}`, is_dir: true, size: 10, size_status: 'ready', size_managed: true,
    modified: '2000-01-01T00:00:00Z', mode: 'drwxr-xr-x',
  }))
  await page.route('**/api/fs/search', route => route.fulfill({
    contentType: 'application/x-ndjson',
    body: [...results.map(entry => ({ entry, scanned: 2, skipped: 0 })), { done: true, scanned: 2, skipped: 0 }]
      .map(update => JSON.stringify(update)).join('\n') + '\n',
  }))
  const checked: string[] = []
  await page.route('**/api/fs/details?**', route => {
    const path = new URL(route.request().url()).searchParams.get('path')!
    checked.push(path)
    return route.fulfill({ json: { ...results[0], path, size: 24 } })
  })
  await page.goto('/#path=%2FFiles')
  await page.getByRole('button', { name: 'Search beneath this folder', exact: true }).click()
  await enterSearchQuery(page, 'Media')
  await page.getByRole('button', { name: 'Search', exact: true }).click()
  await expect(page.getByRole('status')).toContainText('Search complete')
  await expect.poll(() => !!socket).toBe(true)
  const changed = page.locator('[data-file-entry]').filter({ has: page.getByText('Media', { exact: true }) })
  await expect(changed.getByText('10 B', { exact: true })).toBeVisible()
  socket!.send(JSON.stringify({ type: 'managed-sizes-updated', managed_sizes: { scope: '/Files', paths: ['/Files/Media'] } }))
  await expect(changed.getByText('24 B', { exact: true })).toBeVisible()
  const other = page.locator('[data-file-entry]').filter({ has: page.getByText('Media backup', { exact: true }) })
  await expect(other.getByText('10 B', { exact: true })).toBeVisible()
  expect(checked).toEqual(['/Files/Media'])
})

test('automatic size publication updates a descendant in an open search', async ({ page }) => {
  test.setTimeout(60_000)
  const fixture = await featureFixture(page, 'managed-size-search')
  const branch = `${fixture.path}/branch`
  const media = `${branch}/Media`
  const backup = `${fixture.path}/Media backup`
  await fixture.mkdir(branch)
  await fixture.mkdir(media)
  await fixture.mkdir(backup)
  await fixture.write(`${media}/video.txt`, '0123456789')
  await fixture.write(`${backup}/video.txt`, 'backup')
  const settings = '/api/fs/jobs/managed-sizes'
  const { enabled } = await (await page.request.get(settings)).json()
  const { csrf_token } = await (await page.request.get('/api/session')).json()
  const headers = { 'X-WebFile-CSRF': csrf_token }
  if (!enabled) expect((await page.request.put(settings, { headers, data: { enabled: true } })).ok()).toBe(true)
  try {
    const calculation = await fixture.start('calculate_size', [fixture.path], '')
    await expect.poll(async () => {
      const { operations } = await (await page.request.get('/api/fs/operations')).json()
      return operations.find((operation: { id: string }) => operation.id === calculation.id)?.state
    }, { timeout: 15_000 }).toBe('completed')
    const management = await (await page.request.get(settings)).json()
    expect(management.roots).toContain(fixture.path)
    const baseline = await (await page.request.get(`${settings}?path=${encodeURIComponent(media)}`)).json()
    expect(baseline.size).toBe(10)

    await page.route('**/api/preferences', route => route.fulfill({ json: { view_mode: 'list' } }))
    await page.goto(`/#path=${encodeURIComponent(fixture.path)}`)
    await page.getByRole('button', { name: 'Search beneath this folder', exact: true }).click()
    await enterSearchQuery(page, 'Media')
    await page.getByRole('button', { name: 'Search', exact: true }).click()
    await expect(page.getByRole('status')).toContainText('Search complete')
    const changed = page.locator('[data-file-entry]').filter({ has: page.getByText('Media', { exact: true }) })
    const other = page.locator('[data-file-entry]').filter({ has: page.getByText('Media backup', { exact: true }) })
    await expect(changed).toBeVisible()
    await expect(other).toBeVisible()

    await fixture.write(`${media}/next.txt`, 'next')
    await expect(changed.getByText('14 B', { exact: true })).toBeVisible({ timeout: 30_000 })
    await expect(other).toBeVisible()
  } finally {
    await page.request.delete(`${settings}?path=${encodeURIComponent(fixture.path)}`, { headers })
    if (!enabled) await page.request.put(settings, { headers, data: { enabled: false } })
  }
})

test('search can be cancelled in the main view and late responses cannot restore a closed search', async ({ page }) => {
  let release: () => void = () => {}
  const held = new Promise<void>(resolve => { release = resolve })
  await page.route('**/api/fs/search', async route => {
    await held
    await route.fulfill({ contentType: 'application/x-ndjson', body: JSON.stringify({ done: true, scanned: 0, skipped: 0 }) + '\n' }).catch(() => {})
  })
  await page.goto('/')
  await page.getByRole('button', { name: 'Search beneath this folder', exact: true }).click()
  await enterSearchQuery(page, 'pending')
  await page.getByRole('button', { name: 'Search', exact: true }).click()
  await expect(page.getByRole('dialog')).toHaveCount(0)
  await page.getByRole('button', { name: 'Cancel search', exact: true }).click()
  await expect(page.getByRole('status')).toContainText('Search cancelled')
  await page.getByRole('button', { name: 'Back to folder', exact: true }).click()
  release()
  await expect(page.getByRole('region', { name: 'Search results', exact: true })).toHaveCount(0)
  await expect(page.getByRole('button', { name: 'Refresh', exact: true })).toBeVisible()
})
