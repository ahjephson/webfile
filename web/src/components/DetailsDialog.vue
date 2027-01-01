<script setup lang="ts">
import { computed, nextTick, onBeforeUnmount, ref, watch } from 'vue'
import Button from 'primevue/button'
import ProgressSpinner from 'primevue/progressspinner'
import AppDialog from '@/components/AppDialog.vue'
import { api } from '@/api/client'
import type { FileDetails, FolderSizeStaleReason } from '@/types/files'
import FolderSize from './FolderSize.vue'

const props = defineProps<{ visible: boolean; path: string; overlay: boolean; sizeRevision: number; sizeStaleReason?: FolderSizeStaleReason }>()
const emit = defineEmits<{
  'update:visible': [value: boolean]
  error: [message: string]
  'size-ready': [value: FileDetails]
}>()

const details = ref<FileDetails | null>(null)
const audio = computed(() => details.value?.properties?.audio)
const audioTags = computed(() => [
  { label: 'Title', value: audio.value?.title },
  { label: 'Artist', value: audio.value?.artist },
  { label: 'Album', value: audio.value?.album },
  { label: 'Track', value: audio.value?.track },
].filter(tag => tag.value))
const loading = ref(false)
const dockedHeader = ref<HTMLElement | null>(null)
let sizePoll: number | null = null
let loadRequest = 0
let detailsController: AbortController | null = null
let scan = ''

const permissionRows = [
  { label: 'Owner', read: 0o400, write: 0o200, execute: 0o100 },
  { label: 'Group', read: 0o040, write: 0o020, execute: 0o010 },
  { label: 'Other', read: 0o004, write: 0o002, execute: 0o001 },
]

watch([() => props.visible, () => props.path], ([visible], _previous, onCleanup) => {
  loadRequest++
  stopSizePoll()
  if (visible && props.path) {
    details.value = null
    detailsController = new AbortController()
    scan = crypto.randomUUID()
    const active = scan
    onCleanup(() => {
      detailsController?.abort()
      void api.cancelDetails(active).catch(() => undefined)
    })
    void load(false)
  }
}, { immediate: true })

watch(() => props.sizeRevision, () => {
  if (props.visible && props.path) void load(false)
})

onBeforeUnmount(() => { loadRequest++; stopSizePoll() })

watch(() => props.overlay, async overlay => {
  if (overlay || !props.visible || !document.activeElement?.closest('.webfile-details')) return
  await nextTick()
  dockedHeader.value?.querySelector('button')?.focus({ preventScroll: true })
})

async function load(refresh: boolean) {
  stopSizePoll()
  const request = ++loadRequest
  const path = props.path
  const current = () => request === loadRequest && props.visible && props.path === path
  if (!details.value || refresh) loading.value = true
  try {
    const result = await api.details(path, refresh, detailsController?.signal, { scan, properties: true })
    if (!current()) return
    details.value = result
    if (result.is_dir && result.size_status === 'ready') emit('size-ready', result)
    if (result.is_dir && (result.size_status === 'calculating' || result.size_refreshing)) {
      sizePoll = window.setTimeout(() => void load(false), 500)
    } else if (result.is_dir) {
      const deadline = Date.parse((result.size_retry_at ?? (result.size_stale_reason ? result.size_expires_at : result.size_stale_at)) ?? '')
      if (Number.isFinite(deadline)) {
        sizePoll = window.setTimeout(() => void load(false), Math.min(2_147_483_647, Math.max(1000, deadline - Date.now())))
      }
    }
  } catch (err) {
    if (current()) emit('error', err instanceof Error ? err.message : String(err))
  } finally {
    if (current()) loading.value = false
  }
}

function stopSizePoll() {
  if (sizePoll !== null) window.clearTimeout(sizePoll)
  sizePoll = null
}

function checked(bit: number) {
  if (!details.value) return false
  return (Number.parseInt(details.value.mode_octal, 8) & bit) !== 0
}

function formatBytes(value: number) {
  if (value < 1024) return `${value} B`
  const units = ['KiB', 'MiB', 'GiB', 'TiB', 'PiB']
  let size = value / 1024
  let unit = 0
  while (size >= 1024 && unit < units.length - 1) {
    size /= 1024
    unit++
  }
  return `${size.toFixed(size >= 10 ? 1 : 2)} ${units[unit]}`
}

function formatDuration(seconds: number) {
  if (seconds < 1) return `${Number(seconds.toFixed(2))} s`
  const total = Math.round(seconds)
  const hours = Math.floor(total / 3600)
  const minutes = Math.floor(total / 60) % 60
  const tail = String(total % 60).padStart(2, '0')
  return hours ? `${hours}:${String(minutes).padStart(2, '0')}:${tail}` : `${minutes}:${tail}`
}
</script>

<template>
  <component :is="overlay ? AppDialog : 'aside'" v-if="overlay || visible"
    v-bind="overlay ? { visible, modal: true, header: 'Details', style: { width: 'min(28rem, 94vw)' }, contentStyle: { padding: 0 } } : { 'aria-label': 'Details' }"
    class="webfile-details"
    :class="!overlay && 'flex h-full w-[clamp(17rem,38%,28rem)] shrink-0 flex-col border-l border-zinc-800 bg-zinc-900 text-zinc-100'"
    @update:visible="emit('update:visible', $event)">
    <header v-if="!overlay" ref="dockedHeader" class="flex h-12 shrink-0 items-center justify-between border-b border-zinc-800 px-4">
      <h2 class="font-semibold">Details</h2>
      <Button v-tooltip.bottom="'Close details'" icon="pi pi-times" severity="secondary" text rounded aria-label="Close details" @click="emit('update:visible', false)" />
    </header>
    <div v-if="loading" class="grid min-h-24 flex-1 place-items-center"><ProgressSpinner class="h-9 w-9" /></div>
    <div v-else-if="details" class="min-h-0 flex-1 space-y-6 overflow-auto p-4">
      <div class="grid grid-cols-[minmax(0,1fr)_minmax(0,2fr)] gap-x-4 gap-y-2 text-sm">
        <span class="text-zinc-500">Name</span><span class="break-all">{{ details.name }}</span>
        <span class="text-zinc-500">Path</span><span class="break-all font-mono text-xs">{{ details.path }}</span>
        <span class="text-zinc-500">Type</span><span>{{ details.is_symlink ? 'Symbolic link' : details.is_dir ? 'Folder' : 'File' }}</span>
        <span class="text-zinc-500">Size</span>
        <span v-if="details.size_status === 'calculating'" class="inline-flex items-center gap-2 text-zinc-400"><i class="pi pi-spinner pi-spin" /> Calculating</span>
        <span v-else-if="details.size_status === 'error'" class="webfile-text-error" :title="details.size_error">Unavailable</span>
        <FolderSize v-else :text="details.size_managed && details.size_status !== 'ready' ? '—' : formatBytes(details.size)"
          :incomplete="details.size_incomplete" :stale-reason="sizeStaleReason || details.size_stale_reason" :managed="details.size_managed" :needs-attention="details.size_needs_attention" />
        <template v-if="details.size_managed && details.size_calculated_at">
          <span class="text-zinc-500">Size calculated</span><span>{{ new Date(details.size_calculated_at).toLocaleString() }}</span>
        </template>
        <span class="text-zinc-500">Modified</span><span>{{ new Date(details.modified).toLocaleString() }}</span>
        <span v-if="details.link_target" class="text-zinc-500">Target</span><span v-if="details.link_target" class="break-all font-mono text-xs">{{ details.link_target }}</span>
      </div>

      <section v-if="details.properties?.image" aria-label="Image properties" class="space-y-3">
        <h3 class="font-semibold">Image</h3>
        <dl class="grid grid-cols-[minmax(0,1fr)_minmax(0,2fr)] gap-x-4 gap-y-2 text-sm">
          <dt class="text-zinc-500">Format</dt><dd>{{ details.properties.image.format }}</dd>
          <dt class="text-zinc-500">Dimensions</dt><dd>{{ details.properties.image.width }} × {{ details.properties.image.height }} px</dd>
          <template v-if="details.properties.image.color_model">
            <dt class="text-zinc-500">Color model</dt><dd>{{ details.properties.image.color_model }}</dd>
          </template>
        </dl>
      </section>

      <section v-if="details.properties?.video" aria-label="Video properties" class="space-y-3">
        <h3 class="font-semibold">Video</h3>
        <dl class="grid grid-cols-[minmax(0,1fr)_minmax(0,2fr)] gap-x-4 gap-y-2 text-sm">
          <dt class="text-zinc-500">Dimensions</dt><dd>{{ details.properties.video.width }} × {{ details.properties.video.height }} px</dd>
          <template v-if="details.properties.video.duration_seconds !== undefined">
            <dt class="text-zinc-500">Duration</dt><dd>{{ formatDuration(details.properties.video.duration_seconds) }}</dd>
          </template>
          <template v-if="details.properties.video.codec">
            <dt class="text-zinc-500">Codec</dt><dd class="wrap-anywhere">{{ details.properties.video.codec }}</dd>
          </template>
          <dt class="text-zinc-500">Container</dt><dd>{{ details.properties.video.container }}</dd>
        </dl>
      </section>

      <section v-if="audio" aria-label="Audio properties" class="space-y-3">
        <h3 class="font-semibold">Audio</h3>
        <dl class="grid grid-cols-[minmax(0,1fr)_minmax(0,2fr)] gap-x-4 gap-y-2 text-sm">
          <template v-for="tag in audioTags" :key="tag.label">
            <dt class="text-zinc-500">{{ tag.label }}</dt><dd class="wrap-anywhere">{{ tag.value }}</dd>
          </template>
          <template v-if="audio.duration_seconds !== undefined">
            <dt class="text-zinc-500">Duration</dt><dd>{{ formatDuration(audio.duration_seconds) }}</dd>
          </template>
          <template v-if="audio.codec">
            <dt class="text-zinc-500">Codec</dt><dd class="wrap-anywhere">{{ audio.codec }}</dd>
          </template>
          <template v-if="audio.container">
            <dt class="text-zinc-500">Container</dt><dd>{{ audio.container }}</dd>
          </template>
          <template v-if="audio.sample_rate_hz !== undefined">
            <dt class="text-zinc-500">Sample rate</dt><dd>{{ audio.sample_rate_hz / 1000 }} kHz</dd>
          </template>
          <template v-if="audio.channels !== undefined">
            <dt class="text-zinc-500">Channels</dt>
            <dd>{{ audio.channels === 1 ? 'Mono' : audio.channels === 2 ? 'Stereo' : audio.channels }}</dd>
          </template>
          <template v-if="audio.bitrate_bps !== undefined">
            <dt class="text-zinc-500">Bitrate</dt><dd>{{ Math.round(audio.bitrate_bps / 1000) }} kbps</dd>
          </template>
        </dl>
      </section>

      <section class="space-y-3">
        <h3 class="font-semibold">Ownership</h3>
        <div class="grid grid-cols-[minmax(0,1fr)_minmax(0,2fr)] gap-x-4 gap-y-2 text-sm">
          <span class="text-zinc-500">Owner</span><span class="wrap-anywhere">{{ details.owner }} <span class="text-zinc-500">(UID {{ details.uid }})</span></span>
          <span class="text-zinc-500">Group</span><span class="wrap-anywhere">{{ details.group }} <span class="text-zinc-500">(GID {{ details.gid }})</span></span>
        </div>
      </section>

      <section v-if="!details.is_symlink" class="space-y-3">
        <div class="flex items-center justify-between">
          <h3 class="font-semibold">Permissions</h3>
          <span class="font-mono text-sm text-zinc-400">{{ details.mode_octal }}</span>
        </div>
        <div class="grid grid-cols-4 items-center gap-y-3 text-sm">
          <span />
          <span class="text-center text-zinc-500">Read</span>
          <span class="text-center text-zinc-500">Write</span>
          <span class="text-center text-zinc-500">Execute</span>
          <template v-for="row in permissionRows" :key="row.label">
            <span>{{ row.label }}</span>
            <span class="text-center" :class="checked(row.read) ? 'webfile-text-success' : 'text-zinc-700'">{{ checked(row.read) ? 'Yes' : '—' }}</span>
            <span class="text-center" :class="checked(row.write) ? 'webfile-text-success' : 'text-zinc-700'">{{ checked(row.write) ? 'Yes' : '—' }}</span>
            <span class="text-center" :class="checked(row.execute) ? 'webfile-text-success' : 'text-zinc-700'">{{ checked(row.execute) ? 'Yes' : '—' }}</span>
          </template>
        </div>
      </section>
    </div>
  </component>
</template>
