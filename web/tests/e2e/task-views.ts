import { expect, type Locator, type Page } from '@playwright/test'

export async function openTaskHistory(page: Page) {
  const drawer = page.getByRole('complementary', { name: 'Tasks', exact: true })
  if (!await drawer.isVisible()) await page.getByRole('button', { name: 'Open tasks', exact: true }).click()
  await drawer.getByRole('button', { name: 'Task history and jobs', exact: true }).click()
  const dialog = page.getByRole('dialog', { name: 'Tasks', exact: true })
  await expect(dialog).toBeVisible()
  return dialog
}

export async function openJobs(page: Page) {
  await page.getByRole('button', { name: /^Jobs \(\d+ active or queued\)$/ }).click()
  return page.getByRole('dialog', { name: 'Tasks', exact: true })
}

export function taskRow(dialog: Locator, label: string) {
  return dialog.getByRole('region', { name: /Task history results|Job results/ })
    .getByRole('button').filter({ hasText: label })
}

export async function selectTask(dialog: Locator, label: string) {
  await taskRow(dialog, label).click()
  return dialog.getByRole('article')
}
