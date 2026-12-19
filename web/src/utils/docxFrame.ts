import { renderAsync } from 'docx-preview'

const contents = document.getElementById('contents')!
const styles = document.getElementById('styles')!

async function render(event: MessageEvent) {
  if (event.source !== window.parent || event.data?.type !== 'word-document' || !(event.data.buffer instanceof ArrayBuffer)) return
  window.removeEventListener('message', render)
  try {
    await renderAsync(event.data.buffer, contents, styles, {
      renderAltChunks: false,
      renderComments: false,
      renderChanges: false,
      ignoreLastRenderedPageBreak: false,
      useBase64URL: true,
    })
    for (const link of contents.querySelectorAll('a[href]')) link.removeAttribute('href')
    window.parent.postMessage({ type: 'word-rendered' }, event.origin)
  } catch {
    window.parent.postMessage({ type: 'word-render-failed' }, event.origin)
  }
  document.addEventListener('keydown', key => {
    if (key.key === 'Escape') window.parent.postMessage({ type: 'word-escape' }, event.origin)
  })
}

document.addEventListener('click', event => {
  if (event.target instanceof Element && event.target.closest('a')) event.preventDefault()
}, true)
window.addEventListener('message', render)
window.parent.postMessage({ type: 'word-frame-ready' }, '*')
