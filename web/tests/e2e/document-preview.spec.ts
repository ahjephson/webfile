import { expect, test } from '@playwright/test'
import JSZip from 'jszip'
import { featureFixture } from './feature-fixture'

test('CSV opens as a grid and can still be edited as text', async ({ page }) => {
  const fixture = await featureFixture(page, 'document-preview')
  await fixture.write(`${fixture.path}/Sales.csv`, 'Month,Notes\nJanuary,"New, recurring"\n')
  await page.goto(`/#path=${encodeURIComponent(fixture.path)}`)
  await page.locator('[data-file-entry]').filter({ hasText: 'Sales.csv' }).dblclick()

  const grid = page.getByRole('table', { name: 'Spreadsheet data' })
  await expect(grid.getByRole('columnheader', { name: 'B', exact: true })).toBeVisible()
  await expect(grid.getByRole('cell', { name: 'New, recurring', exact: true })).toBeVisible()
  await page.getByRole('button', { name: 'Edit as text', exact: true }).click()
  await expect(page.getByRole('region', { name: 'Text editor' })).toBeVisible()
})

test('XLSX switches worksheets and retries a preview error', async ({ page }) => {
  await page.route('**/api/fs/content-type**', route => route.fulfill({ json: { content_type: 'application/zip' } }))
  let secondAttempts = 0
  await page.route('**/api/fs/document-preview**', async route => {
    const sheet = new URL(route.request().url()).searchParams.get('sheet')
    if (sheet === '1' && secondAttempts++ === 0) {
      await route.fulfill({ status: 503, json: { error: 'Try again shortly.' } })
      return
    }
    await route.fulfill({ json: sheet === '1' ? {
      sheets: ['Sales', 'Forecast'], rows: [['Next quarter', '85']],
    } : {
      sheets: ['Sales', 'Forecast'], rows: [['Actual sales', '', '$1,234.50']],
      cell_styles: { 0: { 0: 2 } }, styles: { 2: { bold: true, background: '#234567' } },
      merges: [{ row: 0, column: 0, rows: 1, columns: 2 }],
      charts: [{
        kind: 'bar', title: 'Actuals chart', labels: ['January', 'February'], currency: '€',
        fraction_digits: { minimum: 3, maximum: 3 }, series: [{ name: 'Sales', values: [72, 85.234] }],
      }],
    } })
  })
  await page.goto('/#path=%2FFiles&file=Dashboard.xlsx')
  const grid = page.getByRole('table', { name: 'Spreadsheet data' })
  const headingCell = grid.getByRole('cell', { name: 'Actual sales' })
  await expect(headingCell).toHaveAttribute('colspan', '2')
  await expect(headingCell).toHaveCSS('background-color', 'rgb(35, 69, 103)')
  await expect(grid.getByRole('cell', { name: '$1,234.50', exact: true })).toBeVisible()
  await page.getByRole('button', { name: 'Charts (1)', exact: true }).click()
  await expect(page.getByRole('img', { name: 'Actuals chart', exact: true })).toBeVisible()
  await page.getByText('Chart data', { exact: true }).click()
  await expect(page.getByRole('table', { name: 'Actuals chart data' }).getByRole('cell', { name: /^€85[.,]234$/ })).toBeVisible()
  await page.getByRole('button', { name: 'Cells', exact: true }).click()
  await expect(headingCell).toBeVisible()
  await page.getByRole('combobox', { name: 'Worksheet', exact: true }).selectOption('1')
  await expect(page.getByRole('alert')).toHaveText('Try again shortly.')
  await page.getByRole('button', { name: 'Retry preview' }).click()
  await expect(grid.getByRole('cell', { name: 'Next quarter' })).toBeVisible()
  await expect(grid.getByRole('cell', { name: 'Actual sales' })).toHaveCount(0)
})

test('DOCX renders styled text and an embedded image in a sandboxed frame', async ({ page }) => {
  const fixture = await featureFixture(page, 'formatted-docx')
  const zip = new JSZip()
  zip.file('[Content_Types].xml', `<Types xmlns="http://schemas.openxmlformats.org/package/2006/content-types">
    <Default Extension="rels" ContentType="application/vnd.openxmlformats-package.relationships+xml"/>
    <Default Extension="xml" ContentType="application/xml"/>
    <Default Extension="gif" ContentType="image/gif"/>
    <Override PartName="/word/document.xml" ContentType="application/vnd.openxmlformats-officedocument.wordprocessingml.document.main+xml"/>
    </Types>`)
  zip.file('_rels/.rels', `<Relationships xmlns="http://schemas.openxmlformats.org/package/2006/relationships">
    <Relationship Id="r1" Type="http://schemas.openxmlformats.org/officeDocument/2006/relationships/officeDocument" Target="word/document.xml"/>
    </Relationships>`)
  zip.file('word/_rels/document.xml.rels', `<Relationships xmlns="http://schemas.openxmlformats.org/package/2006/relationships">
    <Relationship Id="rImg" Type="http://schemas.openxmlformats.org/officeDocument/2006/relationships/image" Target="media/image.gif"/>
    </Relationships>`)
  zip.file('word/media/image.gif', 'R0lGODlhAQABAIAAAAAAAP///yH5BAEAAAAALAAAAAABAAEAAAIBRAA7', { base64: true })
  zip.file('word/document.xml', `<w:document xmlns:w="http://schemas.openxmlformats.org/wordprocessingml/2006/main"
    xmlns:r="http://schemas.openxmlformats.org/officeDocument/2006/relationships"
    xmlns:wp="http://schemas.openxmlformats.org/drawingml/2006/wordprocessingDrawing"
    xmlns:a="http://schemas.openxmlformats.org/drawingml/2006/main"
    xmlns:pic="http://schemas.openxmlformats.org/drawingml/2006/picture"><w:body>
    <w:p><w:r><w:rPr><w:b/></w:rPr><w:t>Formatted report</w:t></w:r></w:p>
    <w:p><w:r><w:t>&lt;img src="/should-not-load"&gt;</w:t></w:r></w:p>
    <w:p><w:r><w:drawing><wp:inline><wp:extent cx="152400" cy="152400"/>
      <wp:docPr id="1" name="Image"/>
      <a:graphic><a:graphicData uri="http://schemas.openxmlformats.org/drawingml/2006/picture"><pic:pic>
        <pic:blipFill><a:blip r:embed="rImg"/></pic:blipFill>
        <pic:spPr><a:xfrm><a:off x="0" y="0"/><a:ext cx="152400" cy="152400"/></a:xfrm></pic:spPr>
      </pic:pic></a:graphicData></a:graphic>
    </wp:inline></w:drawing></w:r></w:p>
    </w:body></w:document>`)
  const source = await zip.generateAsync({ type: 'nodebuffer' })
  const { csrf_token } = await (await page.request.get('/api/session')).json()
  const response = await page.request.post(`/api/fs/upload?dir=${encodeURIComponent(fixture.path)}`, {
    headers: { 'X-WebFile-CSRF': csrf_token },
    multipart: { file: { name: 'Formatted.docx', mimeType: 'application/vnd.openxmlformats-officedocument.wordprocessingml.document', buffer: source } },
  })
  expect(response.status()).toBe(201)
  await page.goto(`/#path=${encodeURIComponent(fixture.path)}`)
  await page.locator('[data-file-entry]').filter({ hasText: 'Formatted.docx' }).dblclick()

  const frame = page.locator('iframe[title="Word document preview"]')
  await expect(frame).toHaveAttribute('sandbox', 'allow-scripts')
  const document = page.frameLocator('iframe[title="Word document preview"]')
  await expect(document.getByText('Formatted report', { exact: true })).toHaveCSS('font-weight', '700')
  await expect(document.getByText('<img src="/should-not-load">', { exact: true })).toBeVisible()
  const image = document.locator('img')
  await expect(image).toHaveAttribute('src', /^data:image\/gif;base64,/)
  await expect(image).toHaveJSProperty('naturalWidth', 1)
})

test('DOCX falls back to text, headings and tables when formatted rendering is unavailable', async ({ page }) => {
  await page.route('**/api/fs/content-type**', route => route.fulfill({ json: { content_type: 'application/zip' } }))
  await page.route('**/api/fs/document-preview/word?**', route => route.fulfill({ status: 422 }))
  await page.route('**/api/fs/document-preview?**', route => route.fulfill({ json: {
    blocks: [
      { text: 'Quarterly report', heading: 1 },
      { text: '<img src="/should-not-load">' },
      { table: [['Revenue', '42']] },
    ],
    truncated: true,
  } }))
  await page.goto('/#path=%2FFiles&file=Report.docx')
  const contents = page.getByRole('article', { name: 'Document contents' })
  await expect(contents.getByRole('heading', { name: 'Quarterly report' })).toBeVisible()
  await expect(contents.getByText('<img src="/should-not-load">', { exact: true })).toBeVisible()
  await expect(contents.locator('img')).toHaveCount(0)
  await expect(contents.getByRole('cell', { name: 'Revenue' })).toBeVisible()
  await expect(page.getByText('Partial preview.', { exact: false })).toBeVisible()
})
