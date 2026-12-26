import { expect, test, type Page } from '@playwright/test'

const entries = (page: Page) => page.locator('[data-file-entry]')
const selected = (page: Page) => entries(page).filter({ has: page.locator('[data-selection-control][aria-pressed="true"]') })

async function openListing(page: Page, view: 'list' | 'grid', count: number) {
  await page.route('**/api/preferences', route => route.fulfill({ json: { view_mode: view } }))
  await page.route('**/api/fs/dir**', route => route.fulfill({ json: {
    path: '/Files',
    entries: Array.from({ length: count }, (_, index) => ({
      name: `Note ${index + 1}.txt`, path: `/Files/Note ${index + 1}.txt`, is_dir: false,
      size: 32, modified: '2026-01-01T00:00:00Z', mode: '-rw-r--r--',
    })),
  } }))
  await page.goto('/#path=%2FFiles')
  await expect(entries(page).first()).toContainText('Note 1.txt')
}

for (const view of ['list', 'grid'] as const) {
  test(`dragging from empty space selects ${view} items without opening them`, async ({ page }) => {
    await openListing(page, view, 3)
    const viewport = (await page.locator('[data-file-viewport]').boundingBox())!
    const first = (await entries(page).nth(0).boundingBox())!
    const second = (await entries(page).nth(1).boundingBox())!
    const start = { x: viewport.x + 3, y: first.y + 4 }
    const end = { x: second.x + second.width / 2, y: second.y + second.height / 2 }
    const marquee = page.locator('[data-selection-marquee]')

    await page.mouse.move(start.x, start.y)
    await page.mouse.down()
    await page.mouse.move(end.x, end.y, { steps: 6 })
    await expect(marquee).toBeVisible()
    await expect(selected(page)).toHaveCount(2)
    await page.mouse.up()
    await expect(marquee).toHaveCount(0)
    await expect(selected(page)).toHaveCount(2)
    await expect(page).not.toHaveURL(/file=/)

    await page.keyboard.down('Control')
    await page.mouse.move(start.x, start.y)
    await page.mouse.down()
    await page.mouse.move(first.x + first.width / 2, first.y + first.height / 2, { steps: 6 })
    await page.mouse.up()
    await page.keyboard.up('Control')
    await expect(selected(page)).toHaveCount(1)
    await expect(selected(page).first()).toContainText('Note 2.txt')

    await page.mouse.move(start.x, start.y)
    await page.mouse.down()
    await page.mouse.move(end.x, end.y, { steps: 6 })
    await expect(selected(page)).toHaveCount(2)
    await page.keyboard.press('Escape')
    await page.mouse.up()
    await expect(marquee).toHaveCount(0)
    await expect(selected(page)).toHaveCount(1)
    await expect(selected(page).first()).toContainText('Note 2.txt')

    await page.mouse.click(viewport.x + 3, viewport.y + 3)
    await expect(selected(page)).toHaveCount(0)
  })
}

test('drag selection and regular item clicks survive a backward clock adjustment', async ({ page }) => {
  await openListing(page, 'list', 3)
  const viewport = (await page.locator('[data-file-viewport]').boundingBox())!
  const first = (await entries(page).first().boundingBox())!
  const second = (await entries(page).nth(1).boundingBox())!
  await page.evaluate(() => {
    const now = Date.now
    Date.now = () => now() - 60_000
  })

  await page.mouse.move(viewport.x + 3, first.y + 4)
  await page.mouse.down()
  await page.mouse.move(second.x + 96, second.y + second.height / 2)
  await expect(page.locator('[data-selection-marquee]')).toBeVisible()
  await page.mouse.up()
  await expect(selected(page)).toHaveCount(2)

  await page.mouse.click(first.x + 96, first.y + first.height / 2)
  await expect(selected(page)).toHaveCount(1)
  await expect(selected(page).first()).toContainText('Note 1.txt')
})

test('Delete only acts on the new selection after drag selection finishes', async ({ page }) => {
  await openListing(page, 'list', 3)
  const first = (await entries(page).first().boundingBox())!
  await page.mouse.click(first.x + 96, first.y + first.height / 2)
  await expect(selected(page)).toHaveCount(1)
  await expect(selected(page).first()).toContainText('Note 1.txt')

  const viewport = (await page.locator('[data-file-viewport]').boundingBox())!
  const second = (await entries(page).nth(1).boundingBox())!
  await page.mouse.move(viewport.x + 3, second.y + 4)
  await page.mouse.down()
  await page.mouse.move(second.x + 96, second.y + second.height / 2)
  await expect(selected(page)).toHaveCount(1)
  await expect(selected(page).first()).toContainText('Note 2.txt')

  const confirmation = page.getByRole('alertdialog', { name: 'Delete' })
  await page.keyboard.press('Delete')
  await expect(confirmation).toHaveCount(0)
  await expect(page.locator('[data-selection-marquee]')).toBeVisible()
  await page.mouse.up()
  await page.keyboard.press('Delete')
  await expect(confirmation).toContainText('Note 2.txt')
})

test('drag selection starts at the list edge after scrolling horizontally', async ({ page }) => {
  await page.setViewportSize({ width: 350, height: 700 })
  await openListing(page, 'list', 80)
  const viewport = page.locator('[data-file-viewport]')
  await viewport.evaluate(element => { element.scrollLeft = 48 })
  await expect.poll(() => viewport.evaluate(element => element.scrollLeft)).toBeGreaterThan(8)
  const bounds = (await viewport.boundingBox())!
  const first = (await entries(page).first().boundingBox())!
  const second = (await entries(page).nth(1).boundingBox())!

  await page.mouse.move(bounds.x + 3, first.y + 4)
  await page.mouse.down()
  await page.mouse.move(bounds.x + 90, second.y + second.height / 2)
  await page.mouse.up()
  await expect(selected(page)).toHaveCount(2)
  await expect(selected(page).last()).toContainText('Note 2.txt')
})

test('drag selection scrolls the listing and retains entries that leave the viewport', async ({ page }) => {
  await openListing(page, 'list', 80)
  const viewport = page.locator('[data-file-viewport]')
  const bounds = (await viewport.boundingBox())!
  const first = (await entries(page).first().boundingBox())!
  await page.mouse.move(bounds.x + 3, first.y + 4)
  await page.mouse.down()
  await page.mouse.move(first.x + 96, bounds.y + bounds.height - 2, { steps: 8 })
  await expect(entries(page).filter({ has: page.getByText('Note 1.txt', { exact: true }) })).toHaveCount(0)
  await page.mouse.up()

  const count = page.getByLabel(/^\d+ selected$/)
  await expect.poll(async () => Number.parseInt(await count.getAttribute('aria-label') ?? '', 10)).toBeGreaterThan(20)
  await viewport.evaluate(element => { element.scrollTop = 0 })
  await expect(selected(page).first()).toContainText('Note 1.txt')
})
