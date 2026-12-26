import { expect, type APIRequestContext, type Page } from '@playwright/test'
import { randomUUID } from 'node:crypto'

export async function featureFixture(page: Page, prefix: string, { openRoot = false } = {}) {
  if (openRoot) {
    await page.goto('/')
    await expect(page).toHaveURL(/#path=/)
  }
  return fileFixture(page.request, prefix)
}

export async function fileFixture(request: APIRequestContext, prefix: string) {
  const { csrf_token } = await (await request.get('/api/session')).json()
  const headers = { 'X-WebFile-CSRF': csrf_token }
  let parent = process.env.WEBFILE_E2E_FIXTURE_PARENT
  if (!parent) {
    const listing = await (await request.get('/api/fs/dir?path=%2F')).json()
    const root = listing.single_root_path || listing.entries[0].path
    parent = root === '/WSL Root' ? `${root}/tmp` : root
  }
  const path = `${parent}/${prefix}-${randomUUID().slice(0, 8)}`
  const mkdir = async (target: string) => {
    const response = await request.post('/api/fs/mkdir', { headers, data: { path: target } })
    expect(response.ok()).toBe(true)
  }
  const write = async (target: string, content: string, { overwrite = false } = {}) => {
    const url = `/api/fs/file?path=${encodeURIComponent(target)}`
    const fileHeaders: Record<string, string> = { ...headers, 'Content-Type': 'text/plain' }
    if (overwrite) {
      const existing = await request.get(url)
      expect(existing.ok()).toBe(true)
      fileHeaders['If-Match'] = (await existing.json()).etag
    } else {
      fileHeaders['If-None-Match'] = '*'
    }
    const response = await request.put(url, { headers: fileHeaders, data: content })
    expect(response.ok(), await response.text()).toBe(true)
  }
  const read = async (target: string) => {
    const response = await request.get(`/api/fs/file?path=${encodeURIComponent(target)}`)
    expect(response.ok()).toBe(true)
    return (await response.json()).content as string
  }
  const exists = async (target: string) => (await request.get(`/api/fs/file?path=${encodeURIComponent(target)}`)).ok()
  const start = async (kind: string, sources: string[], destination: string, skipMissingSources?: boolean) => {
    const response = await request.post('/api/fs/operations', { headers, data: { kind, sources, destination, skip_missing_sources: skipMissingSources } })
    expect(response.status()).toBe(202)
    return response.json()
  }
  await mkdir(path)
  return { path, mkdir, write, read, exists, start }
}
