import { expect, test } from '@playwright/test'
import { createServer, request } from 'node:http'
import type { AddressInfo } from 'node:net'

test('a proxy sign-in redirect opens reauthentication without losing editor text', async ({ page, baseURL }) => {
  const upstream = new URL(baseURL!)
  let expired = false
  let redirects = 0
  let signInVisits = 0
  let connections = 0
  let closeSocket: (() => void) | undefined
  const server = createServer((incoming, response) => {
    const target = incoming.url ?? '/'
    if (!target.startsWith('/') || target.startsWith('//') || target.includes('\\')) {
      response.writeHead(400).end()
      return
    }
    const { pathname } = new URL(target, upstream)
    if (expired && (pathname === '/api/session' || pathname === '/')) {
      redirects++
      response.writeHead(302, { Location: '/sign-in' }).end()
      return
    }
    if (pathname === '/sign-in') {
      signInVisits++
      response.setHeader('Content-Type', 'text/html; charset=utf-8')
      if (incoming.method === 'POST') {
        expired = false
        response.end('<!doctype html><title>Signed in</title><h1>Signed in</h1>')
      } else {
        response.end('<!doctype html><title>Gateway sign-in</title><form method="post"><button>Continue sign-in</button></form>')
      }
      return
    }
    if (pathname === '/api/session') {
      response.setHeader('Content-Type', 'application/json')
      response.end(JSON.stringify({ authenticated: true, mode: 'proxy', user: { username: 'proxy-user', uid: 1000 }, csrf_token: 'test-csrf' }))
      return
    }
    const forwarded = request(upstream, {
      path: target,
      method: incoming.method,
      headers: { ...incoming.headers, host: upstream.host },
    }, result => {
      response.writeHead(result.statusCode ?? 502, result.headers)
      result.pipe(response)
    })
    forwarded.on('error', () => { response.writeHead(502).end() })
    incoming.pipe(forwarded)
  })
  await new Promise<void>((resolve, reject) => {
    server.once('error', reject)
    server.listen(0, '127.0.0.1', resolve)
  })
  try {
    const { port } = server.address() as AddressInfo
    await page.route('**/api/fs/dir**', route => route.fulfill({ json: { path: '/docs', entries: [] } }))
    await page.route('**/api/fs/content-type**', route => route.fulfill({ json: { content_type: 'text/plain' } }))
    await page.route('**/api/fs/file**', route => route.fulfill({ json: { content: 'original', etag: 'original' } }))
    await page.routeWebSocket('**/api/fs/ws', socket => {
      connections++
      closeSocket = () => { void socket.close({ code: 1008 }) }
    })
    await page.goto(`http://127.0.0.1:${port}/#path=%2Fdocs&file=notes.txt`)
    await page.getByRole('textbox', { name: 'Editor content' }).focus()
    await page.keyboard.type('UNSAVED_PROXY')
    await expect(page.getByText('Unsaved changes', { exact: true })).toBeVisible()
    await expect.poll(() => connections).toBe(1)
    expired = true
    closeSocket!()

    const dialog = page.getByRole('dialog', { name: 'Session expired' })
    await expect(dialog).toBeVisible()
    expect(redirects).toBeGreaterThanOrEqual(1)
    expect(signInVisits).toBe(0)
    const popup = page.context().waitForEvent('page')
    await dialog.getByRole('link', { name: 'Open sign-in' }).click()
    const login = await popup
    await login.getByRole('button', { name: 'Continue sign-in' }).click()
    await expect(login.getByRole('heading', { name: 'Signed in' })).toBeVisible()
    await login.close()

    await dialog.getByRole('button', { name: 'Try again' }).click()
    await expect(dialog).toBeHidden()
    await expect.poll(() => connections).toBe(2)
    await expect(page.locator('.view-lines')).toContainText('UNSAVED_PROXY')
    await expect(page.getByText('Unsaved changes', { exact: true })).toBeVisible()
  } finally {
    await new Promise<void>(resolve => {
      server.close(() => resolve())
      server.closeAllConnections()
    })
  }
})

test('failed session deletion is visible and sign out can be retried', async ({ page }) => {
  let attempts = 0, signedOut = false
  await page.route('**/api/session', route => route.fulfill({ json: {
    authenticated: !signedOut, mode: 'pam', user: { username: 'logout-test' }, csrf_token: 'test-csrf',
  } }))
  await page.route('**/api/fs/dir**', route => route.fulfill({ json: { path: '/', entries: [] } }))
  await page.route('**/api/fs/operations', route => route.fulfill({ json: { operations: [] } }))
  await page.routeWebSocket('**/api/fs/ws', () => {})
  await page.route('**/api/logout', route => {
    if (++attempts === 1) return route.fulfill({ status: 500, json: { error: 'could not delete session; try signing out again' } })
    signedOut = true
    return route.fulfill({ status: 204 })
  })
  await page.goto('/')
  await page.getByRole('button', { name: 'Sign out', exact: true }).click()
  await expect(page.getByText('Could not sign out', { exact: true })).toBeVisible()
  await expect(page.getByRole('button', { name: 'Sign out', exact: true })).toBeVisible()
  await page.getByRole('button', { name: 'Sign out', exact: true }).click()
  await expect(page.getByLabel('Username', { exact: true })).toBeVisible()
  expect(attempts).toBe(2)
})

test('proxy-authenticated sessions use the configured external logout URL', async ({ page, browserName }) => {
  test.skip(browserName !== 'chromium', 'Playwright WebKit cannot fulfill intercepted requests with redirect responses')
  let logoutRequests = 0
  let externalLogoutMethod = ''
  let externalLogoutOrigin = ''
  await page.route('**/api/session', route => route.fulfill({
    json: {
      authenticated: true,
      mode: 'proxy',
      user: { username: 'proxy-user', uid: 1000, gid: 1000, home: '/home/proxy-user' },
      csrf_token: 'csrf-token',
      elevation_available: true,
      elevated: false,
      logout_url: '/_auth/logout',
    },
  }))
  await page.route('**/api/logout', route => {
    logoutRequests++
    return route.fulfill({ status: 204 })
  })
  await page.route('**/_auth/logout', async route => {
    externalLogoutMethod = route.request().method()
    externalLogoutOrigin = route.request().headers().origin ?? ''
    return route.fulfill({ status: 303, headers: { location: '/_auth/signed-out' } })
  })
  await page.route('**/_auth/signed-out', route => route.fulfill({
    contentType: 'text/html',
    body: '<!doctype html><title>Signed out</title><h1>Signed out</h1>',
  }))

  await page.goto('/')
  const applicationOrigin = new URL(page.url()).origin
  await page.getByRole('button', { name: 'Sign out' }).click()

  await expect.poll(() => logoutRequests).toBe(1)
  await expect(page).toHaveURL(/\/_auth\/signed-out$/)
  await expect(page.getByRole('heading', { name: 'Signed out' })).toBeVisible()
  expect(externalLogoutMethod).toBe('POST')
  expect(externalLogoutOrigin).toBe(applicationOrigin)
})

test('proxy mode does not offer the WebFile password form when identity is missing', async ({ page }) => {
  await page.route('**/api/session', route => route.fulfill({
    json: { authenticated: false, mode: 'proxy' },
  }))

  await page.goto('/')

  await expect(page.getByRole('heading', { name: 'External authentication required' })).toBeVisible()
  await expect(page.getByLabel('Username')).toHaveCount(0)
  await expect(page.getByLabel('Password')).toHaveCount(0)
})

test('session network errors do not show the WebFile password form', async ({ page }) => {
  await page.route('**/api/session', route => route.abort('connectionfailed'))

  await page.goto('/')

  await expect(page.getByRole('heading', { name: 'Unable to connect to WebFile' })).toBeVisible()
  await expect(page.getByText('WebFile could not be reached. Check your connection and try again.')).toBeVisible()
  await expect(page.getByLabel('Username')).toHaveCount(0)
  await expect(page.getByLabel('Password')).toHaveCount(0)
})

test('a transient session refresh failure retains an established proxy session', async ({ page }) => {
  let sessionRequests = 0
  await page.route('**/api/session', route => {
    sessionRequests++
    if (sessionRequests > 1) return route.abort('connectionfailed')
    return route.fulfill({
      json: {
        authenticated: true,
        mode: 'proxy',
        user: { username: 'proxy-user', uid: 1000, gid: 1000, home: '/home/proxy-user' },
        csrf_token: 'csrf-token',
        elevation_available: true,
        elevated: true,
        elevation_expires_at: new Date(Date.now() + 50).toISOString(),
      },
    })
  })

  await page.goto('/')

  await expect(page.getByText('proxy-user', { exact: true })).toBeVisible()
  await expect.poll(() => sessionRequests).toBeGreaterThan(1)
  await expect(page.getByText('proxy-user', { exact: true })).toBeVisible()
  await expect(page.getByRole('heading', { name: 'Unable to connect to WebFile' })).toHaveCount(0)
  await expect(page.getByLabel('Username')).toHaveCount(0)
  await expect(page.getByLabel('Password')).toHaveCount(0)
})
