<script setup lang="ts">
import { onBeforeUnmount, onMounted, ref } from 'vue'
import DocumentPreview from '@/components/DocumentPreview.vue'
import zipScript from 'jszip/dist/jszip.min.js?url&no-inline'
// The package's browser build is a classic script for the opaque iframe.
import wordScript from '../../node_modules/docx-preview/dist/docx-preview.min.js?url&no-inline'
import frameScript from '@/utils/docxFrame.js?url&no-inline'
import { api } from '@/api/client'

const props = defineProps<{ path: string; active?: boolean }>()
const emit = defineEmits<{ escape: [] }>()
const frame = ref<HTMLIFrameElement>()
const loading = ref(true)
const fallback = ref(false)
const request = new AbortController()
const scripts = [zipScript, wordScript, frameScript].map(script => new URL(script, window.location.href))
const source = `<!doctype html>
<html lang="en">
<meta charset="utf-8">
<meta name="viewport" content="width=device-width, initial-scale=1">
<meta http-equiv="Content-Security-Policy" content="default-src 'none'; script-src ${scripts.map(url => url.origin + url.pathname).join(' ')}; style-src 'unsafe-inline'; img-src data: blob:; font-src data: blob:; base-uri 'none'; form-action 'none'">
<title>Word document preview</title>
<style>
  html,body{margin:0;min-height:100%;background:#d4d4d8}
  #contents > .docx-wrapper{min-height:100vh;align-items:safe center;background:transparent;padding:1rem}
  #contents > .docx-wrapper > .docx{width:min(8.5in,calc(100vw - 2rem));min-height:11in;padding:clamp(1.2rem,7vw,.85in)}
</style>
<div id="styles"></div>
<main id="contents" aria-label="Formatted document"></main>
${scripts.map(url => `<script src="${url.href}" defer><\/script>`).join('\n')}
</html>`

let timeout: ReturnType<typeof setTimeout> | undefined
let sent = false

function showBasicPreview() {
  clearTimeout(timeout)
  request.abort()
  loading.value = false
  fallback.value = true
}

async function onMessage(event: MessageEvent) {
  const target = frame.value?.contentWindow
  if (!target || event.source !== target || event.origin !== 'null' || fallback.value) return
  switch (event.data?.type) {
    case 'word-frame-ready':
      if (sent) return
      sent = true
      try {
        const buffer = await api.wordPreviewSource(props.path, request.signal)
        if (!request.signal.aborted) target.postMessage({ type: 'word-document', buffer }, '*', [buffer])
      } catch {
        if (!request.signal.aborted) showBasicPreview()
      }
      break
    case 'word-rendered':
      clearTimeout(timeout)
      loading.value = false
      break
    case 'word-render-failed':
      showBasicPreview()
      break
    case 'word-escape':
      if (props.active !== false) emit('escape')
      break
  }
}

onMounted(() => {
  window.addEventListener('message', onMessage)
  timeout = setTimeout(showBasicPreview, 20000)
})
onBeforeUnmount(() => {
  clearTimeout(timeout)
  request.abort()
  window.removeEventListener('message', onMessage)
})
</script>

<template>
  <div v-if="fallback" class="flex h-full min-h-0 w-full min-w-0 flex-col">
    <p role="status" class="border-b border-zinc-800 px-4 py-2 text-xs text-zinc-400">Formatted preview unavailable. Showing the text preview.</p>
    <DocumentPreview class="flex-1" :path="path" kind="document" />
  </div>
  <div v-else class="relative h-full min-h-0 w-full min-w-0" :aria-busy="loading">
    <p v-if="loading" role="status" class="absolute inset-x-0 top-0 p-5 text-sm text-zinc-400">Loading formatted preview…</p>
    <iframe ref="frame" title="Word document preview" sandbox="allow-scripts" :srcdoc="source" class="block h-full w-full border-0" :class="{ invisible: loading }" />
  </div>
</template>
