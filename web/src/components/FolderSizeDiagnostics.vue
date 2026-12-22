<script setup lang="ts">
import { onBeforeUnmount, ref } from 'vue'
import Button from 'primevue/button'
import { api, type FolderSizeDiagnostics } from '@/api/client'

const metrics = ref<FolderSizeDiagnostics | null>(null)
const loading = ref(false)
const failed = ref(false)
const count = new Intl.NumberFormat()
const decimal = new Intl.NumberFormat(undefined, { maximumFractionDigits: 1 })
let request: AbortController | undefined

function bytes(value: number) {
  if (value < 1024) return `${count.format(value)} B`
  if (value < 1024 ** 2) return `${decimal.format(value / 1024)} KiB`
  if (value < 1024 ** 3) return `${decimal.format(value / 1024 ** 2)} MiB`
  return `${decimal.format(value / 1024 ** 3)} GiB`
}

async function refresh() {
  if (loading.value) return
  const controller = new AbortController()
  request = controller
  loading.value = true
  failed.value = false
  try {
    metrics.value = await api.folderSizeDiagnostics(controller.signal)
  } catch {
    if (!controller.signal.aborted) failed.value = true
  } finally {
    loading.value = false
  }
}

function toggle(event: Event) {
  if ((event.currentTarget as HTMLDetailsElement).open) void refresh()
}

onBeforeUnmount(() => request?.abort())
</script>

<template>
  <details class="rounded-lg border border-zinc-800" @toggle="toggle">
    <summary class="cursor-pointer px-3 py-2.5 text-sm font-semibold text-zinc-100">Folder size diagnostics</summary>
    <div class="border-t border-zinc-800 p-3">
      <div class="flex flex-wrap items-center justify-between gap-2">
        <p class="text-xs text-zinc-500">Cache usage for the current filesystem session.</p>
        <Button label="Refresh diagnostics" :icon="loading ? 'pi pi-spin pi-spinner' : 'pi pi-refresh'" severity="secondary" size="small" text :aria-busy="loading" @click="refresh" />
      </div>
      <p v-if="loading && !metrics" role="status" class="mt-2 text-sm text-zinc-400">Loading diagnostics…</p>
      <p v-if="failed" role="status" class="mt-2 text-sm text-zinc-400">Couldn’t load folder size diagnostics. Try refreshing.</p>
      <dl v-if="metrics" class="mt-2 grid grid-cols-[minmax(0,1fr)_auto] gap-x-4 gap-y-2 text-sm">
        <dt>Cache backend</dt><dd>{{ metrics.backend === 'sqlite' ? 'SQLite' : 'Memory' }}</dd>
        <dt>Cache entries</dt><dd>{{ count.format(metrics.entries) }} / {{ count.format(metrics.max_entries) }}</dd>
        <dt>Known stale totals</dt><dd>{{ count.format(metrics.stale_entries) }}</dd>
        <template v-if="metrics.backend === 'sqlite'">
          <dt>Restored and awaiting recalculation</dt><dd>{{ count.format(metrics.restored_entries) }}</dd>
        </template>
        <dt>Queued or running scans</dt><dd>{{ count.format(metrics.pending_scans) }}</dd>
        <dt>Fresh for</dt><dd>{{ metrics.fresh_for }}</dd>
        <dt>Retained for</dt><dd>{{ metrics.retain_for }}</dd>
        <dt>In-memory cache (estimated)</dt><dd>{{ bytes(metrics.estimated_memory_bytes) }}</dd>
        <template v-if="metrics.backend === 'sqlite'">
          <dt>Database on disk</dt><dd>{{ metrics.sqlite_disk_bytes === null ? 'Unavailable' : bytes(metrics.sqlite_disk_bytes) }}</dd>
        </template>
      </dl>
      <p v-if="metrics" class="mt-3 text-xs text-zinc-500">
        The memory estimate covers cache entries, paths and eviction metadata.
        <template v-if="metrics.backend === 'sqlite'">Disk usage includes the SQLite journal and shared-memory files.</template>
      </p>
    </div>
  </details>
</template>

<style scoped>
dd {
  text-align: end;
  font-variant-numeric: tabular-nums;
}
</style>
