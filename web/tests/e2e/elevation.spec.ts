import { expect, test } from '@playwright/test'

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
