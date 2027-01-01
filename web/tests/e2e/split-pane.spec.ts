import { expect, test, type Page, type Locator } from '@playwright/test'
import { featureFixture } from './feature-fixture'
import { openJobs } from './task-views'

test('resizing Details preserves focus and leaves Settings above the workspace', async ({ page }) => {
  await page.setViewportSize({ width: 1180, height: 800 })
  await page.goto('/')
  const opener = page.getByRole('button', { name: 'Open details', exact: true })
  const docked = page.getByRole('complementary', { name: 'Details', exact: true })
  const overlay = page.getByRole('dialog', { name: 'Details', exact: true })
  await opener.click()
  await expect(docked).toBeVisible()
  await page.getByRole('button', { name: 'Settings', exact: true }).click()
  const settings = page.getByRole('dialog', { name: 'Settings', exact: true })
  const theme = settings.getByRole('combobox', { name: 'Theme', exact: true })
  await expect(theme).toBeFocused()
  await page.setViewportSize({ width: 390, height: 844 })
  await expect(docked).toBeHidden()
  await expect(overlay).toBeHidden()
  await expect(theme).toBeFocused()
  await page.keyboard.press('Escape')
  await expect(settings).toBeHidden()

  await opener.click()
  await expect(overlay.getByRole('button', { name: 'Close', exact: true })).toBeFocused()
  await page.setViewportSize({ width: 1180, height: 800 })
  await expect(overlay).toBeHidden()
  await expect(docked.getByRole('button', { name: 'Close details', exact: true })).toBeFocused()
})

type StartedOperation = { kind: string; sources: string[]; destination?: string }
const entry = (path: string, directory = false) => ({
  name: path.split('/').pop()!, path, is_dir: directory, size: 100,
  modified: '2000-01-01T00:00:00Z', mode: directory ? 'drwxr-xr-x' : '-rw-r--r--',
})

type WorkspaceStart = 'root' | 'navigate' | { view: 'list' | 'grid' }

async function workspace(page: Page, start: WorkspaceStart = { view: 'list' }, beforeListing?: (path: string) => Promise<void>) {
  const started: StartedOperation[] = []
  const reads = new Map<string, number>()
  const folderSizes = new Map<string, number>()
  const savedSplit = typeof start === 'object' ? start : undefined
  if (savedSplit) {
    const session = await page.request.get('/api/session')
    expect(session.ok()).toBe(true)
    const { user } = await session.json()
    await page.addInitScript(username => {
      const key = `webfile-workspace:${username}`
      if (sessionStorage.getItem(key) === null) {
        sessionStorage.setItem(key, JSON.stringify({ split: true, active: 'right' }))
      }
    }, user?.username ?? '')
  }
  await page.addInitScript(() => {
    const sockets: unknown[] = []
    class MockSocket {
      static OPEN = 1
      static CONNECTING = 0
      readyState = 1
      path = ''
      onopen: null | (() => void) = null
      onmessage: null | ((event: { data: string }) => void) = null
      onclose: null | (() => void) = null
      constructor() { sockets.push(this); queueMicrotask(() => this.onopen?.()) }
      send(data: string) { const message = JSON.parse(data); if (message.type === 'subscribe-directory') this.path = message.path }
      close() { this.readyState = 3; this.onclose?.() }
    }
    Object.defineProperty(window, 'WebSocket', { configurable: true, value: MockSocket })
    Object.assign(window, { __splitSockets: sockets })
  })
  await page.route('**/api/preferences', route => route.fulfill({ json: route.request().method() === 'PUT'
    ? route.request().postDataJSON() : { view_mode: savedSplit?.view ?? 'list', show_hidden: false } }))
  await page.route('**/api/fs/dir**', async route => {
    const path = new URL(route.request().url()).searchParams.get('path') ?? '/'
    reads.set(path, (reads.get(path) ?? 0) + 1)
    await beforeListing?.(path)
    const entries = path === '/' ? [entry('/Files', true)]
      : path === '/Files' ? [entry('/Files/a', true), entry('/Files/b', true)]
      : [entry(`${path}/child`, true), entry(`${path}/first.txt`), entry(`${path}/second.txt`)]
    return route.fulfill({ json: { path, entries: entries.map(item => folderSizes.has(item.path)
      ? { ...item, size: folderSizes.get(item.path), size_status: 'ready', size_managed: true }
      : item), single_root_path: '/Files' } })
  })
  await page.route('**/api/fs/operations', route => {
    if (route.request().method() !== 'POST') return route.fulfill({ json: { operations: [] } })
    const body = route.request().postDataJSON() as StartedOperation
    started.push(body)
    return route.fulfill({ json: { ...body, id: `task-${started.length}`, state: 'completed', phase: 'completed',
      created_at: new Date().toISOString(), updated_at: new Date().toISOString(), completed_items: body.sources.length, total_items: body.sources.length } })
  })
  const left = page.locator('[data-pane="left"]')
  const right = page.locator('[data-pane="right"]')
  await page.goto(savedSplit ? '/#path=%2FFiles%2Fa&rightPath=%2FFiles%2Fb' : '/')
  if (!savedSplit) {
    await expect(left.getByRole('navigation', { name: 'Breadcrumb' })).toHaveAttribute('data-single-root', 'true')
    await expect(left.getByText('a', { exact: true })).toBeVisible()
    if (start === 'root') return { left, right, started, reads, folderSizes }
    await page.getByRole('button', { name: 'Split view', exact: true }).click()
    await left.getByText('a', { exact: true }).dblclick()
    await expect(left.getByRole('button', { name: 'a', exact: true })).toBeVisible()
    await right.getByText('b', { exact: true }).dblclick()
  }
  // Both folders contain the same filenames. Wait for the destination's rows,
  // not a matching name left over from the listing shared when splitting.
  await expect(left.locator('[data-drop-directory="/Files/a/child"]')).toBeVisible()
  await expect(right.locator('[data-drop-directory="/Files/b/child"]')).toBeVisible()
  return { left, right, started, reads, folderSizes }
}

test('published managed totals refresh both visible split panes', async ({ page }) => {
  const { left, right, folderSizes } = await workspace(page)
  const leftChild = left.locator('[data-drop-directory="/Files/a/child"]')
  const rightChild = right.locator('[data-drop-directory="/Files/b/child"]')
  folderSizes.set('/Files/a/child', 24)
  folderSizes.set('/Files/b/child', 48)
  const subscriptions = () => page.evaluate(() => {
    const sockets = (window as unknown as { __splitSockets: Array<{ readyState: number; path: string }> }).__splitSockets
    return sockets.filter(socket => socket.readyState === 1 && socket.path).map(socket => socket.path).sort()
  })
  await expect.poll(subscriptions).toEqual(['/Files/a', '/Files/b'])
  await page.evaluate(() => {
    const sockets = (window as unknown as { __splitSockets: Array<{ readyState: number; path: string; onmessage: (event: { data: string }) => void }> }).__splitSockets
    const progress = { type: 'operation-updated', operation: {
      id: 'managed-sizes', kind: 'refresh_folder_sizes', state: 'running', sources: ['/Files'], items_done: 2,
      updated_at: new Date().toISOString(),
    } }
    const publish = { type: 'managed-sizes-updated', managed_sizes: {
      scope: '/Files', paths: ['/Files/a/child', '/Files/b/child'],
    } }
    for (const socket of sockets.filter(item => item.readyState === 1 && item.path)) {
      socket.onmessage({ data: JSON.stringify(progress) })
      socket.onmessage({ data: JSON.stringify(publish) })
    }
  })
  await expect(leftChild.getByText('24 B', { exact: true })).toBeVisible()
  await expect(rightChild.getByText('48 B', { exact: true })).toBeVisible()
})

test('saving automatic folder sizing refreshes the right pane after closing split view', async ({ page }) => {
  const { left, right, folderSizes } = await workspace(page)
  let enabled = false
  await page.route('**/api/fs/jobs/managed-sizes', route => {
    if (route.request().method() === 'PUT') {
      enabled = route.request().postDataJSON().enabled
      folderSizes.set('/Files/b/child', 32)
    }
    return route.fulfill({ json: { enabled, roots: ['/Files/b'] } })
  })
  await right.getByText('first.txt', { exact: true }).click()
  await page.getByRole('button', { name: 'Close split view' }).click()
  await expect(left).toBeHidden()

  await page.getByRole('button', { name: 'Settings', exact: true }).click()
  const settings = page.getByRole('dialog', { name: 'Settings', exact: true })
  const automatic = settings.getByRole('switch', { name: 'Automatically refresh folder sizes' })
  await expect(automatic).toBeEnabled()
  await automatic.check()
  await settings.getByRole('button', { name: 'Save settings', exact: true }).click()
  await expect(settings).toBeHidden()
  expect(enabled).toBe(true)
  await expect(right.locator('[data-drop-directory="/Files/b/child"]').getByText('32 B', { exact: true })).toBeVisible()
})

async function transferToOtherPane(page: Page, pane: Locator, mode: 'Copy' | 'Move') {
  await pane.locator('[tabindex="0"]').last().focus()
  await page.getByRole('button', { name: 'Actions', exact: true }).click()
  await page.getByRole('menuitem', { name: `${mode} to other pane`, exact: true }).click()
}

test('the Jobs folder picker starts in the visible right pane after closing split view', async ({ page }) => {
  const { left, right } = await workspace(page)
  await right.getByText('first.txt', { exact: true }).click()
  await page.getByRole('button', { name: 'Close split view' }).click()
  await expect(left).toBeHidden()

  const jobs = await openJobs(page)
  await jobs.getByRole('button', { name: 'Actions', exact: true }).click()
  await page.getByRole('menuitem', { name: 'Generate video thumbnails…', exact: true }).click()
  const picker = page.getByRole('dialog', { name: 'Generate video thumbnails', exact: true })
  await expect(picker.getByText('/Files/b', { exact: true })).toBeVisible()
})

test('opening split view shares an already loaded folder without refetching it', async ({ page }) => {
  const { left, right, reads } = await workspace(page, 'root')
  await left.getByText('a', { exact: true }).click()
  const before = [...reads.entries()]
  for (let index = 0; index < 3; index++) {
    await page.getByRole('button', { name: 'Split view', exact: true }).click()
    await expect(right.getByText('a', { exact: true })).toBeVisible()
    await expect(left).toHaveAttribute('data-pane-position', 'left')
    await expect(left.getByText('1 selected', { exact: true })).toBeVisible()
    expect([...reads.entries()]).toEqual(before)
    await left.locator('[tabindex="0"]').last().focus()
    await page.getByRole('button', { name: 'Close split view' }).click()
  }
})

test('reopening split view shares the current folder without reloading or remounting the active pane', async ({ page }) => {
  const { left, right, reads } = await workspace(page, 'navigate')
  await right.getByText('first.txt', { exact: true }).click()
  const viewport = await right.locator('[data-file-viewport]').elementHandle()
  await page.getByRole('button', { name: 'Close split view' }).click()
  const beforeB = reads.get('/Files/b')
  const beforeA = reads.get('/Files/a')!
  await page.getByRole('button', { name: 'Split view', exact: true }).click()
  await expect(right).toHaveAttribute('data-pane-position', 'left')
  await expect(left).toHaveAttribute('data-pane-position', 'right')
  await expect(left.getByText('first.txt', { exact: true })).toBeVisible()
  await expect(left.locator('[data-drop-directory="/Files/b/child"]')).toBeVisible()
  expect((await right.boundingBox())!.x).toBeLessThan((await left.boundingBox())!.x)
  await expect(right.getByText('1 selected', { exact: true })).toBeVisible()
  expect(await viewport!.evaluate(el => el.isConnected)).toBe(true)
  expect(reads.get('/Files/b')).toBe(beforeB)
  expect(reads.get('/Files/a')).toBe(beforeA)
  await page.reload()
  await expect(right.getByText('first.txt', { exact: true })).toBeVisible()
  await expect(right).toHaveAttribute('data-pane-position', 'left')
})

for (const view of ['list', 'grid'] as const) {
  for (const modifier of ['plain', 'control', 'shift'] as const) {
    test(`${view} single-pane drag uses ${modifier} modifiers for selected files`, async ({ page }) => {
      const { left, right, started } = await workspace(page, 'root')
      await left.getByText('a', { exact: true }).dblclick()
      await left.getByRole('button', { name: `${view === 'grid' ? 'Grid' : 'List'} view`, exact: true }).click()
      const source = left.locator('[data-file-entry]').filter({ hasText: 'first.txt' })
      const second = left.locator('[data-file-entry]').filter({ hasText: 'second.txt' })
      const folder = left.locator('[data-file-entry]').filter({ hasText: 'child' })
      await expect(source).toHaveAttribute('draggable', 'true')
      await source.click()
      await second.click({ modifiers: ['Control'] })
      await drag(page, source, folder, modifier === 'control', modifier === 'shift')
      await expect.poll(() => started.length).toBe(1)
      expect(started[0]).toMatchObject({ kind: modifier === 'control' ? 'copy' : 'move', sources: ['/Files/a/first.txt', '/Files/a/second.txt'], destination: '/Files/a/child' })
      await expect(right).toHaveCount(0)
      await drag(page, folder, folder)
      expect(started).toHaveLength(1)
      await drag(page, folder, left.locator('[data-file-viewport]'))
      expect(started).toHaveLength(1)
    })
  }

  for (const input of ['mouse', 'touch'] as const) {
    test(`full ${view} ${input} current breadcrumb selects the open folder without reloading`, async ({ page }) => {
      const { left } = await workspace(page, { view })
      let reads = 0
      await page.route('**/api/fs/dir**', route => {
        const path = new URL(route.request().url()).searchParams.get('path')!
        reads++
        return route.fulfill({ json: { path, single_root_path: '/Files', entries: Array.from({ length: 100 }, (_, index) => entry(`${path}/filled-${index}.txt`)) } })
      })
      await left.getByRole('button', { name: 'Refresh', exact: true }).click()
      const item = left.getByText('filled-0.txt', { exact: true })
      await expect(item).toBeVisible()
      await left.getByRole('button', { name: 'Show selection controls', exact: true }).click()
      await item.click()
      await expect(left.getByText('1 selected', { exact: true })).toBeVisible()
      const before = reads
      const current = left.locator('nav [aria-current="page"]')
      if (input === 'touch') await current.tap()
      else await current.click()
      await expect(left).toHaveAttribute('data-current-folder-selected', 'true')
      await expect(left.getByText('1 selected', { exact: true })).toHaveCount(0)
      expect(reads).toBe(before)
      if (input === 'touch') await item.tap()
      else await item.click()
      await expect(left).not.toHaveAttribute('data-current-folder-selected', 'true')
      await expect(left.getByText('1 selected', { exact: true })).toBeVisible()
      await current.click()
      await expect(left).toHaveAttribute('data-current-folder-selected', 'true')
      await left.locator('nav').getByRole('button', { name: 'Files', exact: true }).click()
      await expect(left).not.toHaveAttribute('data-current-folder-selected', 'true')
    })
    for (const name of ['child', 'first.txt']) {
      test(`${view} ${input} background selects only the current folder and ${name} clears its border`, async ({ page }) => {
        await page.setViewportSize({ width: 1100, height: 1000 })
        const { left, right } = await workspace(page, { view })
        await left.getByRole('button', { name: 'Show selection controls', exact: true }).click()
        await expect(left).not.toHaveAttribute('data-current-folder-selected', 'true')
        const viewport = left.locator('[data-file-viewport]')
        const box = (await viewport.boundingBox())!
        const background = { position: { x: box.width - 20, y: box.height - 20 } }
        if (input === 'touch') await viewport.tap(background)
        else await viewport.click(background)
        await expect(left).toHaveAttribute('data-current-folder-selected', 'true')
        expect(await viewport.evaluate(el => getComputedStyle(el).boxShadow)).not.toBe('none')
        expect(await left.evaluate(el => getComputedStyle(el, '::after').content)).toBe('none')
        await expect(left.getByText('1 selected', { exact: true })).toHaveCount(0)
        const item = left.getByText(name, { exact: true })
        if (input === 'touch') await item.tap()
        else await item.click()
        await expect(left).not.toHaveAttribute('data-current-folder-selected', 'true')
        expect(await viewport.evaluate(el => getComputedStyle(el).boxShadow)).toBe('none')
        await expect(left.getByText('1 selected', { exact: true })).toBeVisible()
        await viewport.click(background)
        await right.locator('[tabindex="0"]').last().focus()
        await expect(left).toHaveAttribute('data-current-folder-selected', 'true')
        await expect(right).not.toHaveAttribute('data-current-folder-selected', 'true')
        await left.locator('nav').getByRole('button', { name: 'Files', exact: true }).click()
        await expect(left).not.toHaveAttribute('data-current-folder-selected', 'true')
      })
    }
  }
}

test('panes navigate, select, filter and restore independently with one shared toolbar', async ({ page }) => {
  const { left, right } = await workspace(page, 'navigate')
  await left.getByText('first.txt', { exact: true }).click()
  await right.getByText('second.txt', { exact: true }).click()
  await expect(left).toContainText('1 selected')
  await expect(right).toContainText('1 selected')
  await page.keyboard.press('Control+f')
  await expect(right.getByRole('textbox')).toBeVisible()
  await expect(left.getByRole('textbox')).toHaveCount(0)
  await right.getByRole('textbox').fill('second')
  await expect(right.getByText('first.txt', { exact: true })).toHaveCount(0)
  await expect(left.getByText('first.txt', { exact: true })).toBeVisible()
  await right.getByRole('textbox').press('Escape')
  await right.getByText('child', { exact: true }).dblclick()
  await expect(page).toHaveURL(/rightPath=%2Fb%2Fchild/)
  await page.goBack()
  await expect(right.getByRole('button', { name: 'child', exact: true })).toHaveCount(0)
  await expect(left.getByRole('button', { name: 'a', exact: true })).toBeVisible()
  await page.reload()
  await expect(left.getByRole('button', { name: 'a', exact: true })).toBeVisible()
  await expect(right.getByRole('button', { name: 'b', exact: true })).toBeVisible()
  await expect(left).toContainText('1 selected')
  await expect(page.getByRole('button', { name: 'New folder', exact: true })).toHaveCount(1)
  await expect(page.getByRole('button', { name: 'Settings', exact: true })).toHaveCount(1)
})

for (const editorSide of ['left', 'right'] as const) {
  test(`folder history in the other pane preserves an open ${editorSide} editor`, async ({ page }) => {
    const panes = await workspace(page, 'navigate')
    const editorPane = panes[editorSide]
    const folderPane = panes[editorSide === 'left' ? 'right' : 'left']
    const editorFolder = editorSide === 'left' ? 'a' : 'b'
    const folder = editorSide === 'left' ? 'b' : 'a'
    let typeReads = 0
    await page.route('**/api/fs/content-type**', route => {
      typeReads++
      return route.fulfill({ json: { content_type: 'text/plain' } })
    })
    await page.route('**/api/fs/file**', route => route.fulfill({ json: {
      path: `/Files/${editorFolder}/first.txt`, content: 'Original', modified: '2000-01-01T00:00:00Z', etag: 'original',
    } }))
    await editorPane.getByText('first.txt', { exact: true }).dblclick()
    const editor = editorPane.getByRole('textbox', { name: 'Editor content' })
    await editor.focus()
    await page.keyboard.type(' unsaved')
    await expect(editorPane.getByText(/• unsaved/)).toBeVisible()
    await folderPane.getByText('child', { exact: true }).dblclick()
    await expect(folderPane.locator(`[data-drop-directory="/Files/${folder}/child/child"]`)).toBeVisible()
    await folderPane.getByRole('button', { name: 'Parent directory' }).click()
    await expect(folderPane.locator(`[data-drop-directory="/Files/${folder}/child"]`)).toBeVisible()
    await page.goBack()
    await expect(folderPane.locator(`[data-drop-directory="/Files/${folder}/child/child"]`)).toBeVisible()
    await page.goForward()
    await expect(folderPane.locator(`[data-drop-directory="/Files/${folder}/child"]`)).toBeVisible()
    await expect(editorPane.getByLabel('Text editor', { exact: true })).toBeVisible()
    await expect(editorPane.getByText(/• unsaved/)).toBeVisible()
    expect(typeReads).toBe(1)
  })
}

test('unrelated folder history preserves a new unsaved document without a file URL', async ({ page }) => {
  const { left, right } = await workspace(page, 'navigate')
  await left.locator('nav [aria-current="page"]').click()
  await page.getByRole('button', { name: 'New file', exact: true }).click()
  const newDocument = page.getByRole('dialog', { name: 'New document' })
  await newDocument.getByRole('textbox', { name: 'Filename' }).fill('draft.txt')
  await newDocument.getByRole('button', { name: 'Open editor' }).click()
  const editor = left.getByRole('textbox', { name: 'Editor content' })
  await expect(editor).toBeFocused()
  await page.keyboard.type('draft content')
  await expect(left.getByText(/draft\.txt.*unsaved/)).toBeVisible()
  await right.getByText('child', { exact: true }).dblclick()
  await expect(right.locator('[data-drop-directory="/Files/b/child/child"]')).toBeVisible()
  await page.goBack()
  await expect(right.locator('[data-drop-directory="/Files/b/child"]')).toBeVisible()
  await expect(left.getByText(/draft\.txt.*unsaved/)).toBeVisible()
})

test('unrelated folder history does not reload a preview, and its own history can close it', async ({ page }) => {
  const { left, right } = await workspace(page, 'navigate')
  let typeReads = 0
  await page.route('**/api/fs/content-type**', route => {
    typeReads++
    return route.fulfill({ json: { content_type: 'application/pdf' } })
  })
  await right.getByText('second.txt', { exact: true }).dblclick()
  const preview = right.getByLabel('File preview', { exact: true })
  await expect(preview).toBeVisible()
  await left.getByText('child', { exact: true }).dblclick()
  await expect(left.locator('[data-drop-directory="/Files/a/child/child"]')).toBeVisible()
  await page.goBack()
  await expect(left.locator('[data-drop-directory="/Files/a/child"]')).toBeVisible()
  await expect(preview).toBeVisible()
  expect(typeReads).toBe(1)
  await page.goBack()
  await expect(preview).toHaveCount(0)
  await page.goForward()
  await expect(preview).toBeVisible()
  expect(typeReads).toBe(2)
})

test('pane toolbars keep selection fixed at the left and browsing controls at the right at every width', async ({ page }) => {
  const { left, right } = await workspace(page)
  await left.getByText('first.txt', { exact: true }).click()
  await expect(page.getByRole('button', { name: 'Activate left pane' })).toHaveCount(0)
  await expect(page.getByRole('button', { name: 'Copy to right pane' })).toHaveCount(0)
  for (const width of [1440, 900, 390, 320]) {
    await page.setViewportSize({ width, height: 900 })
    for (const pane of [left, right]) {
      await expect.poll(async () => {
        const paneBox = (await pane.boundingBox())!, controls = (await pane.locator('[data-pane-view-controls]').boundingBox())!
        return Math.abs(paneBox.x + paneBox.width - controls.x - controls.width - 12)
      }).toBeLessThan(2)
      await expect.poll(async () => {
        const paneBox = (await pane.boundingBox())!, toggle = (await pane.locator('[data-selection-toolbar] button').first().boundingBox())!
        return Math.abs(toggle.x - paneBox.x - 12)
      }).toBeLessThan(2)
      const toolbar = pane.locator('.webfile-pane-toolbar')
      expect(await toolbar.evaluate(el => el.scrollWidth - el.clientWidth)).toBeLessThanOrEqual(1)
    }
  }
  await page.setViewportSize({ width: 390, height: 900 })
  expect((await page.locator('#webfile-workspace-toolbar header').boundingBox())!.height).toBeLessThan(60)
  await right.getByRole('button', { name: 'More folder actions' }).click()
  await page.getByRole('menuitem', { name: 'Filter this folder', exact: true }).click()
  await right.getByRole('textbox').fill('second')
  await expect(right.getByText('first.txt', { exact: true })).toHaveCount(0)
  await right.getByRole('textbox').press('Escape')
  await expect(right.getByText('first.txt', { exact: true })).toBeVisible()
  await expect(right).toHaveAttribute('data-active', 'true')
  await page.getByRole('button', { name: 'Close split view' }).click()
  const toggle = right.locator('[data-selection-toolbar] button').first()
  const before = (await toggle.boundingBox())!.x
  await right.getByText('first.txt', { exact: true }).click()
  await expect.poll(async () => (await toggle.boundingBox())!.x).toBe(before)
  await expect(right.locator('.webfile-selection-count-label')).toBeHidden()
  await right.getByRole('button', { name: 'More folder actions' }).click()
  await page.getByRole('menuitem', { name: 'Filter this folder', exact: true }).click()
  await expect(right.getByRole('textbox')).toBeVisible()
})

for (const mode of ['Copy', 'Cut'] as const) {
  test(`touch ${mode.toLowerCase()} and Paste targets the open folder without selecting a destination item`, async ({ page }) => {
    const { left, right, started } = await workspace(page)
    await page.setViewportSize({ width: 390, height: 844 })
    await left.getByRole('button', { name: 'Show selection controls', exact: true }).tap()
    await left.getByText('first.txt', { exact: true }).tap()
    await page.getByRole('button', { name: 'Actions', exact: true }).tap()
    await page.getByRole('menuitem', { name: mode, exact: true }).tap()
    await right.locator('nav [aria-current="page"]').tap()
    await expect(right).toHaveAttribute('data-active', 'true')
    await expect(right.getByText('1 selected', { exact: true })).toHaveCount(0)
    await page.getByRole('button', { name: 'Actions', exact: true }).tap()
    await page.getByRole('menuitem', { name: 'Paste', exact: true }).tap()
    await expect.poll(() => started.length).toBe(1)
    expect(started[0]).toMatchObject({ kind: mode === 'Copy' ? 'copy' : 'move', sources: ['/Files/a/first.txt'], destination: '/Files/b' })
  })
}

test('keyboard paste follows the active pane after using a breadcrumb', async ({ page }) => {
  const { left, right, started } = await workspace(page)
  await left.getByText('first.txt', { exact: true }).click()
  await page.keyboard.press('Control+c')
  await right.getByText('child', { exact: true }).dblclick()
  await expect(right.getByRole('button', { name: 'child', exact: true })).toBeVisible()
  const breadcrumb = right.getByRole('button', { name: 'b', exact: true })
  await breadcrumb.focus()
  await page.keyboard.press('Enter')
  await expect(breadcrumb).toHaveAttribute('aria-current', 'page')
  await page.keyboard.press('Control+v')
  await expect.poll(() => started).toMatchObject([{ kind: 'copy', sources: ['/Files/a/first.txt'], destination: '/Files/b' }])
})

test('keyboard paste works after browser back and leaves the folder filter editable', async ({ page }) => {
  const { left, started } = await workspace(page, 'root')
  await left.getByText('a', { exact: true }).dblclick()
  await left.getByText('first.txt', { exact: true }).click()
  await page.keyboard.press('Control+c')
  await left.getByRole('button', { name: 'Files', exact: true }).click()
  await left.getByText('b', { exact: true }).dblclick()
  await left.getByText('child', { exact: true }).dblclick()
  const child = left.getByRole('button', { name: 'child', exact: true })
  await child.focus()
  await page.goBack()
  await expect(child).toHaveCount(0)
  await expect(left.getByRole('button', { name: 'b', exact: true })).toHaveAttribute('aria-current', 'page')
  await page.keyboard.press('Control+v')
  await expect.poll(() => started).toMatchObject([{ kind: 'copy', sources: ['/Files/a/first.txt'], destination: '/Files/b' }])

  await page.keyboard.press('Control+f')
  const filter = left.getByRole('textbox', { name: 'Filter this folder' })
  await expect(filter).toBeFocused()
  await page.keyboard.press('Control+v')
  await filter.press('Escape')
  await page.keyboard.press('Control+v')
  await expect.poll(() => started.length).toBe(2)
})

test('copy/move actions and the clipboard use the other pane and one task list', async ({ page }) => {
  const { left, right, started } = await workspace(page)
  await left.getByText('first.txt', { exact: true }).click()
  await transferToOtherPane(page, left, 'Copy')
  await expect.poll(() => started.length).toBe(1)
  expect(started[0]).toMatchObject({ kind: 'copy', sources: ['/Files/a/first.txt'], destination: '/Files/b' })
  await right.getByText('second.txt', { exact: true }).click()
  await right.getByText('second.txt', { exact: true }).click({ button: 'right' })
  await page.locator('.p-contextmenu').getByRole('menuitem', { name: 'Move to other pane', exact: true }).click()
  await expect.poll(() => started.length).toBe(2)
  expect(started[1]).toMatchObject({ kind: 'move', sources: ['/Files/b/second.txt'], destination: '/Files/a' })
  await left.getByText('first.txt', { exact: true }).click()
  await left.locator('[tabindex="0"]').last().press('Control+x')
  await right.getByText('second.txt', { exact: true }).click()
  await right.locator('[tabindex="0"]').last().press('Control+v')
  await expect.poll(() => started.length).toBe(3)
  expect(started[2]).toMatchObject({ kind: 'move', sources: ['/Files/a/first.txt'], destination: '/Files/b' })
  await page.getByRole('button', { name: 'Open tasks', exact: true }).click()
  await expect(page.getByRole('complementary')).toHaveCount(1)
})

async function drag(page: Page, source: Locator, target: Locator, ctrlKey = false, shiftKey = false) {
  const dataTransfer = await page.evaluateHandle(() => new DataTransfer())
  await source.dispatchEvent('dragstart', { dataTransfer })
  await target.dispatchEvent('dragover', { dataTransfer, ctrlKey: !ctrlKey, shiftKey: false })
  await target.dispatchEvent('dragover', { dataTransfer, ctrlKey, shiftKey })
  await target.dispatchEvent('drop', { dataTransfer, ctrlKey, shiftKey })
  await source.dispatchEvent('dragend', { dataTransfer })
}

for (const view of ['list', 'grid'] as const) {
  test(`${view} highlights the hovered folder and uses the pane only for background drops`, async ({ page }) => {
    // Keep Vue's listener timestamps stable while dispatching synthetic drag events.
    await page.clock.install({ time: new Date('2026-01-01T00:00:00Z') })
    const { left, right, started } = await workspace(page, { view })
    const source = left.locator('[data-file-entry]').filter({ hasText: 'first.txt' })
    const folder = right.locator('[data-file-entry][data-drop-directory="/Files/b/child"]')
    const file = right.locator('[data-file-entry]').filter({ hasText: 'second.txt' })
    const background = right.locator('[data-file-viewport]')
    const dataTransfer = await page.evaluateHandle(() => new DataTransfer())
    await source.dispatchEvent('dragstart', { dataTransfer })
    await folder.getByText('child', { exact: true }).dispatchEvent('dragover', { dataTransfer, ctrlKey: true })
    await expect(folder).toHaveAttribute('data-drop-target', 'true')
    await expect(folder).toHaveClass(/webfile-drop-target/)
    await expect(right.locator('[data-pane-drop-target]')).toHaveCount(0)
    await background.dispatchEvent('dragover', { dataTransfer, ctrlKey: true })
    await expect(folder).not.toHaveAttribute('data-drop-target')
    await expect(right.locator('[data-pane-drop-target]')).toContainText('Copy to /b')
    await file.dispatchEvent('dragover', { dataTransfer, ctrlKey: true })
    await expect(file).not.toHaveAttribute('data-drop-target')
    await expect(right.locator('[data-pane-drop-target]')).toBeVisible()
    await folder.dispatchEvent('dragover', { dataTransfer })
    await folder.dispatchEvent('dragleave', { dataTransfer, relatedTarget: null })
    await expect(folder).not.toHaveAttribute('data-drop-target')
    await expect(right.locator('[data-pane-drop-target]')).toHaveCount(0)
    await folder.dispatchEvent('dragover', { dataTransfer })
    await folder.dispatchEvent('drop', { dataTransfer })
    await source.dispatchEvent('dragend', { dataTransfer })
    await expect.poll(() => started.length).toBe(1)
    expect(started[0]).toMatchObject({ kind: 'move', destination: '/Files/b/child' })
    await expect(folder).not.toHaveAttribute('data-drop-target')
  })

  test(`${view} highlights folders for external file uploads too`, async ({ page }) => {
    // Vue guards bubbled events with listener attachment timestamps. Keep the
    // clock monotonic: a host wall-clock correction can otherwise make this
    // synthetic event appear older than a listener attached earlier.
    await page.clock.install({ time: new Date('2026-01-01T00:00:00Z') })
    let releaseListing!: () => void
    let listingRequested!: () => void
    const held = new Promise<void>(resolve => { releaseListing = resolve })
    const requested = new Promise<void>(resolve => { listingRequested = resolve })
    const ready = workspace(page, 'navigate', async path => {
      if (path !== '/Files/b') return
      listingRequested()
      await held
    })
    // Force the navigation/loading boundary that an immediate mock response
    // usually hides. Matching "child" alone can target the previous listing.
    try {
      await requested
      const pendingRight = page.locator('[data-pane="right"]')
      await expect(pendingRight.getByRole('button', { name: 'b', exact: true })).toBeVisible()
      await expect(pendingRight.locator('[data-drop-directory="/Files/b/child"]')).toHaveCount(0)
    } finally { releaseListing() }
    const { right } = await ready
    await right.getByRole('button', { name: `${view === 'grid' ? 'Grid' : 'List'} view`, exact: true }).click()
    const folder = right.locator('[data-file-entry][data-drop-directory="/Files/b/child"]')
    await expect(folder).toBeVisible()
    const dataTransfer = await page.evaluateHandle(() => {
      const data = new DataTransfer()
      data.items.add(new File(['test'], 'upload.txt', { type: 'text/plain' }))
      return data
    })
    expect(await dataTransfer.evaluate(data => [...data.types])).toContain('Files')
    await folder.dispatchEvent('dragover', { dataTransfer })
    await expect(folder).toHaveAttribute('data-drop-target', 'true')
    await expect(right.locator('[data-pane-drop-target]')).toHaveCount(0)
    await right.locator('[data-file-viewport]').dispatchEvent('dragover', { dataTransfer })
    await expect(folder).not.toHaveAttribute('data-drop-target')
    await expect(right.locator('[data-pane-drop-target]')).toHaveText('Drop files to upload')
  })

  for (const modifier of ['plain', 'control', 'shift'] as const) {
    test(`${view} drag uses ${modifier} modifiers at drop time`, async ({ page }) => {
      const { left, right, started } = await workspace(page, { view })
      const source = left.locator('[data-file-entry]').filter({ hasText: 'first.txt' })
      const target = right.locator('[data-file-entry]').filter({ hasText: 'child' })
      await drag(page, source, target, modifier === 'control', modifier === 'shift')
      await expect.poll(() => started.length).toBe(1)
      expect(started[0]).toMatchObject({ kind: modifier === 'control' ? 'copy' : 'move', sources: ['/Files/a/first.txt'], destination: '/Files/b/child' })
    })
  }
}

test('invalid directory drops and forged external payloads do not start operations', async ({ page }) => {
  const { left, started } = await workspace(page)
  const folder = left.locator('[data-file-entry]').filter({ hasText: 'child' })
  await drag(page, folder, folder)
  expect(started).toHaveLength(0)
  const dataTransfer = await page.evaluateHandle(() => { const data = new DataTransfer(); data.setData('application/x-webfile-items', '/Files/a/child'); return data })
  await left.locator('[data-file-viewport]').dispatchEvent('drop', { dataTransfer })
  expect(started).toHaveLength(0)
})

test('a new split session starts in the current folder after browsing with one pane', async ({ page }) => {
  const { left, right } = await workspace(page)
  await left.locator('nav [aria-current="page"]').click()
  await page.getByRole('button', { name: 'Close split view' }).click()
  await expect(right).toBeHidden()
  await expect(page).toHaveURL(/#path=%2Fa$/)
  await left.locator('[data-drop-directory="/Files/a/child"]').dblclick()
  await expect(left.locator('[data-drop-directory="/Files/a/child/child"]')).toBeVisible()
  await page.reload()
  await expect(left.locator('[data-drop-directory="/Files/a/child/child"]')).toBeVisible()
  await page.getByRole('button', { name: 'Split view', exact: true }).click()
  await expect(right.locator('[data-drop-directory="/Files/a/child/child"]')).toBeVisible()
  await expect(page).toHaveURL(/#path=%2Fa%2Fchild&rightPath=%2Fa%2Fchild$/)
  const divider = page.getByRole('separator', { name: 'Resize panes' })
  await divider.press('ArrowRight')
  await expect(divider).toHaveAttribute('aria-valuenow', '55')
  await divider.press('Home')
  await expect(divider).toHaveAttribute('aria-valuenow', '20')
  await divider.press('End')
  await expect(divider).toHaveAttribute('aria-valuenow', '80')
})

test('closing split view keeps the active search and a new pane starts with its folder', async ({ page }) => {
  const { left, right } = await workspace(page)
  await page.route('**/api/fs/search', route => route.fulfill({
    contentType: 'application/x-ndjson', body: JSON.stringify({ done: true, scanned: 1, skipped: 0 }) + '\n',
  }))
  await right.getByRole('button', { name: 'More folder actions', exact: true }).click()
  await page.getByRole('menuitem', { name: 'Search beneath this folder', exact: true }).click()
  const query = page.getByRole('textbox', { name: 'Search filenames' })
  await query.click()
  await query.fill('second')
  await page.getByRole('button', { name: 'Search', exact: true }).click()
  const results = right.getByRole('heading', { name: 'Search results for “second”' })
  await expect(results).toBeVisible()
  await expect(page).toHaveURL(/rightSearch=/)
  await page.getByRole('button', { name: 'Close split view' }).click()
  await expect(left).toBeHidden()
  await expect(page).toHaveURL(/#path=%2Fb&search=/)
  await expect(results).toBeVisible()
  await page.goBack()
  await expect(right.locator('[data-drop-directory="/Files/b/child"]')).toBeVisible()
  await expect(page).toHaveURL(/#path=%2Fb$/)
  await page.goForward()
  await expect(results).toBeVisible()
  await page.getByRole('button', { name: 'Split view', exact: true }).click()
  await expect(left.locator('[data-drop-directory="/Files/b/child"]')).toBeVisible()
  await expect(results).toBeVisible()
  await expect(page).toHaveURL(/rightSearch=/)
})

for (const side of ['left', 'right'] as const) {
  test(`closing split view uses the ${side} pane location for reload and browser history`, async ({ page }) => {
    const panes = await workspace(page, 'navigate')
    const active = panes[side]
    const hidden = panes[side === 'left' ? 'right' : 'left']
    const folder = side === 'left' ? 'a' : 'b'
    const parentHash = new RegExp(`#path=%2F${folder}$`)
    const childHash = new RegExp(`#path=%2F${folder}%2Fchild$`)
    await active.locator(`[data-drop-directory="/Files/${folder}/child"]`).dblclick()
    await expect(active.locator(`[data-drop-directory="/Files/${folder}/child/child"]`)).toBeVisible()
    const historyLength = await page.evaluate(() => history.length)

    await page.getByRole('button', { name: 'Close split view' }).click()
    await expect(hidden).toBeHidden()
    await expect(page).toHaveURL(childHash)
    expect(await page.evaluate(() => history.length)).toBe(historyLength)

    await page.reload()
    await expect(active.locator(`[data-drop-directory="/Files/${folder}/child/child"]`)).toBeVisible()
    await expect(hidden).toBeHidden()
    await expect(page).toHaveURL(childHash)
    await page.goBack()
    await expect(active.locator(`[data-drop-directory="/Files/${folder}/child"]`)).toBeVisible()
    await expect(page).toHaveURL(parentHash)
    await page.goForward()
    await expect(active.locator(`[data-drop-directory="/Files/${folder}/child/child"]`)).toBeVisible()
    await expect(page).toHaveURL(childHash)

    await active.locator(`[data-drop-directory="/Files/${folder}/child/child"]`).dblclick()
    await expect(page).toHaveURL(new RegExp(`#path=%2F${folder}%2Fchild%2Fchild$`))
  })
}

test('closing split view preserves an open file in the active right pane URL', async ({ page }) => {
  const { left, right } = await workspace(page, 'navigate')
  await page.route('**/api/fs/content-type**', route => route.fulfill({ json: { content_type: 'video/mp4' } }))
  await right.getByText('second.txt', { exact: true }).dblclick()
  const preview = right.getByLabel('File preview', { exact: true })
  await expect(preview).toBeVisible()
  await expect(page).toHaveURL(/rightFile=second\.txt/)

  await page.getByRole('button', { name: 'Close split view' }).click()
  await expect(left).toBeHidden()
  await expect(preview).toBeVisible()
  await expect(page).toHaveURL(/#path=%2Fb&file=second\.txt$/)
  await preview.getByRole('button', { name: 'Back to folder' }).click()
  await expect(preview).toHaveCount(0)
  await expect(page).toHaveURL(/#path=%2Fb$/)
})

test('external changes refresh each pane independently and hidden panes release their watch', async ({ page }) => {
  const { left, right, reads } = await workspace(page)
  const beforeA = reads.get('/Files/a') ?? 0
  const beforeB = reads.get('/Files/b') ?? 0
  await page.evaluate(() => {
    const sockets = (window as unknown as { __splitSockets: Array<{ readyState: number; path: string; onmessage: (event: { data: string }) => void }> }).__splitSockets
    for (const socket of sockets.filter(item => item.readyState === 1 && item.path)) socket.onmessage({ data: JSON.stringify({ type: 'directory-invalidated', path: socket.path }) })
  })
  await expect.poll(() => reads.get('/Files/a') ?? 0).toBeGreaterThan(beforeA)
  await expect.poll(() => reads.get('/Files/b') ?? 0).toBeGreaterThan(beforeB)
  await right.locator('nav [aria-current="page"]').click()
  await page.getByRole('button', { name: 'Close split view' }).click()
  await expect(left).toBeHidden()
  await expect.poll(() => page.evaluate(() => (window as unknown as { __splitSockets: Array<{ readyState: number; path: string }> }).__splitSockets.filter(socket => socket.readyState === 1 && socket.path).length)).toBe(1)
})

test('only the active preview handles Escape and the other pane keeps its location', async ({ page }) => {
  const { left, right } = await workspace(page)
  // A deliberately unsupported MIME type avoids loading an editor or decoder.
  await page.route('**/api/fs/content-type**', route => route.fulfill({ json: { content_type: 'application/pdf' } }))
  await left.getByText('first.txt', { exact: true }).dblclick()
  await right.getByText('second.txt', { exact: true }).dblclick()
  await expect(left.getByLabel('File preview', { exact: true })).toBeVisible()
  await expect(right.getByLabel('File preview', { exact: true })).toBeVisible()
  await page.keyboard.press('Escape')
  await expect(right.getByLabel('File preview', { exact: true })).toHaveCount(0)
  await expect(left.getByLabel('File preview', { exact: true })).toBeVisible()
  await expect(right.getByRole('button', { name: 'b', exact: true })).toBeVisible()
})

test('compact panes fit a narrow viewport and the divider resizes by pointer', async ({ page }) => {
  const { left, right } = await workspace(page)
  const divider = page.getByRole('separator', { name: 'Resize panes' })
  const box = (await divider.boundingBox())!
  await page.mouse.move(box.x + box.width / 2, box.y + 20)
  await page.mouse.down()
  await page.mouse.move(box.x + 80, box.y + 20)
  await page.mouse.up()
  await expect.poll(async () => Number(await divider.getAttribute('aria-valuenow'))).toBeGreaterThan(50)
  await page.setViewportSize({ width: 390, height: 844 })
  const first = (await left.boundingBox())!, second = (await right.boundingBox())!
  expect(second.y).toBeGreaterThan(first.y + first.height)
  expect(first.width).toBeLessThanOrEqual(391)
  expect(second.width).toBeLessThanOrEqual(391)
})

test.describe('real filesystem transfers', () => {
  test.use({ isMobile: false, hasTouch: false, viewport: { width: 1280, height: 900 } })
  test('native Ctrl-drag copies and a pane action moves, refreshing both folders', async ({ page }) => {
    await page.route('**/api/preferences', route => route.fulfill({ json: { view_mode: 'list' } }))
    const fixture = await featureFixture(page, 'split-pane')
    await fixture.mkdir(`${fixture.path}/a`)
    await fixture.mkdir(`${fixture.path}/b`)
    await fixture.write(`${fixture.path}/a/copy.txt`, 'copied through split view')
    await fixture.write(`${fixture.path}/a/move.txt`, 'moved through split view')
    await page.goto(`/#path=${encodeURIComponent(`${fixture.path}/a`)}`)
    await expect(page.getByText('copy.txt', { exact: true })).toBeVisible()
    await page.getByRole('button', { name: 'Split view', exact: true }).click()
    const left = page.locator('[data-pane="left"]'), right = page.locator('[data-pane="right"]')
    await right.getByRole('button', { name: 'Parent directory' }).click()
    await right.getByText('b', { exact: true }).dblclick()
    await expect(right.getByRole('button', { name: 'b', exact: true })).toBeVisible()
    await page.keyboard.down('Control')
    try {
      await left.locator('[data-file-entry]').filter({ hasText: 'copy.txt' }).dragTo(right.locator('[data-file-viewport]'), { targetPosition: { x: 120, y: 120 } })
    } finally { await page.keyboard.up('Control') }
    await expect.poll(() => fixture.exists(`${fixture.path}/b/copy.txt`)).toBe(true)
    expect(await fixture.read(`${fixture.path}/a/copy.txt`)).toBe('copied through split view')
    expect(await fixture.read(`${fixture.path}/b/copy.txt`)).toBe('copied through split view')
    await expect(right.getByText('copy.txt', { exact: true })).toBeVisible()
    await left.getByText('move.txt', { exact: true }).click()
    await transferToOtherPane(page, left, 'Move')
    await expect(right.getByText('move.txt', { exact: true })).toBeVisible()
    await expect(left.getByText('move.txt', { exact: true })).toHaveCount(0)
    expect(await fixture.exists(`${fixture.path}/a/move.txt`)).toBe(false)
    expect(await fixture.read(`${fixture.path}/b/move.txt`)).toBe('moved through split view')
    await right.locator('nav [aria-current="page"]').click()
    await page.getByRole('button', { name: 'Close split view' }).click()
    await fixture.start('copy', [`${fixture.path}/a/copy.txt`], `${fixture.path}/b`)
    const conflict = page.getByRole('dialog', { name: 'Resolve transfer conflict' })
    await expect(conflict).toHaveCount(1)
    await expect(conflict).toBeVisible()
    await conflict.getByRole('button', { name: 'Skip', exact: true }).click()
    await expect(conflict).toHaveCount(0)
    await page.getByRole('button', { name: 'Open tasks', exact: true }).click()
    await expect(page.getByRole('complementary')).toBeVisible()
  })
})

test('closing the inactive pane asks before discarding unsaved editor changes', async ({ page }) => {
  const { left, right } = await workspace(page)
  await page.route('**/api/fs/content-type**', route => route.fulfill({ json: { content_type: 'text/plain' } }))
  await page.route('**/api/fs/file**', route => route.fulfill({ json: {
    path: '/Files/a/first.txt', content: 'Original', modified: '2000-01-01T00:00:00Z', etag: 'original',
  } }))
  await left.getByText('first.txt', { exact: true }).dblclick()
  const editor = left.getByRole('textbox', { name: 'Editor content' })
  await editor.focus()
  await page.keyboard.type(' unsaved')
  await right.locator('nav [aria-current="page"]').click()
  page.once('dialog', dialog => dialog.dismiss())
  await page.getByRole('button', { name: 'Close split view' }).click()
  await expect(left.getByLabel('Text editor', { exact: true })).toBeVisible()
  await expect(left.getByText(/• unsaved/)).toBeVisible()
  await expect(page.getByRole('button', { name: 'Close split view' })).toBeVisible()
  page.once('dialog', dialog => dialog.accept())
  await page.getByRole('button', { name: 'Close split view' }).click()
  await expect(left).toBeHidden()
  await page.getByRole('button', { name: 'Split view', exact: true }).click()
  await expect(left.getByLabel('Text editor', { exact: true })).toHaveCount(0)
})
