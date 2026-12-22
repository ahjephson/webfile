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
  <details class="diagnostics" @toggle="toggle">
    <summary>
      <span class="diagnostics-icon pi pi-database" aria-hidden="true" />
      <span class="diagnostics-label">Folder size diagnostics</span>
      <span class="diagnostics-chevron pi pi-chevron-down" aria-hidden="true" />
    </summary>
    <div class="diagnostics-content p-3">
      <div class="flex flex-wrap items-center justify-between gap-2">
        <p class="diagnostics-note text-xs">Cache usage for the current filesystem session.</p>
        <Button label="Refresh diagnostics" :icon="loading ? 'pi pi-spin pi-spinner' : 'pi pi-refresh'" severity="secondary" size="small" text :aria-busy="loading" @click="refresh" />
      </div>
      <p v-if="loading && !metrics" role="status" class="mt-2 text-sm text-zinc-400">Loading diagnostics…</p>
      <p v-if="failed" role="status" class="mt-2 text-sm text-zinc-400">Couldn’t load folder size diagnostics. Try refreshing.</p>
      <dl v-if="metrics" class="mt-2 grid grid-cols-[minmax(0,1fr)_auto] gap-x-4 gap-y-2 text-sm">
        <dt>Cache backend</dt><dd>{{ metrics.backend === 'sqlite' ? 'SQLite' : 'Memory' }}</dd>
        <template v-if="metrics.backend === 'sqlite'">
          <dt>Lookup mode</dt><dd>{{ metrics.sqlite_lookup === 'direct' ? 'Direct' : 'Preloaded' }}</dd>
        </template>
        <dt>Cache entries</dt><dd>{{ count.format(metrics.entries) }} / {{ count.format(metrics.max_entries) }}</dd>
        <dt>Known stale totals</dt><dd>{{ count.format(metrics.stale_entries) }}</dd>
        <template v-if="metrics.backend === 'sqlite'">
          <dt>Restored and awaiting recalculation</dt><dd>{{ count.format(metrics.restored_entries) }}</dd>
        </template>
        <dt>Queued or running scans</dt><dd>{{ count.format(metrics.pending_scans) }}</dd>
        <dt>Fresh for</dt><dd>{{ metrics.fresh_for }}</dd>
        <dt>Retained for</dt><dd>{{ metrics.retain_for }}</dd>
        <template v-if="metrics.sqlite_lookup !== 'direct'">
          <dt>In-memory cache (estimated)</dt><dd>{{ bytes(metrics.estimated_memory_bytes) }}</dd>
        </template>
        <template v-if="metrics.backend === 'sqlite'">
          <dt>Database on disk</dt><dd>{{ metrics.sqlite_disk_bytes === null ? 'Unavailable' : bytes(metrics.sqlite_disk_bytes) }}</dd>
        </template>
      </dl>
      <div v-if="metrics" class="diagnostics-note mt-3 space-y-1 text-xs">
        <p v-if="metrics.sqlite_lookup === 'direct'">Folder totals are read from SQLite as needed.</p>
        <p v-else>The memory estimate covers cache entries, paths and eviction metadata.</p>
        <p v-if="metrics.backend === 'sqlite'">Disk usage includes the SQLite journal and shared-memory files.</p>
      </div>
    </div>
  </details>
</template>

<style scoped>
.diagnostics {
  border: 1px solid var(--about-border);
  border-radius: 0.75rem;
  background: var(--about-surface);
}

.diagnostics summary {
  display: flex;
  align-items: center;
  gap: 0.75rem;
  min-height: 3rem;
  padding: 0.5rem 0.75rem;
  border-radius: inherit;
  cursor: pointer;
  list-style: none;
}

.diagnostics summary::-webkit-details-marker {
  display: none;
}

.diagnostics summary:hover {
  background: var(--about-hover);
}

.diagnostics summary:focus-visible {
  outline: 2px solid var(--about-accent);
  outline-offset: 2px;
}

.diagnostics-icon {
  display: grid;
  flex: none;
  width: 1.85rem;
  aspect-ratio: 1;
  place-items: center;
  border-radius: 0.5rem;
  background: var(--about-icon-surface);
  color: var(--about-accent);
}

.diagnostics-label {
  flex: 1;
  font-size: 0.875rem;
  font-weight: 600;
}

.diagnostics-chevron {
  color: var(--about-muted);
  font-size: 0.75rem;
}

.diagnostics[open] .diagnostics-chevron {
  rotate: 180deg;
}

.diagnostics-content {
  border-top: 1px solid var(--about-border);
}

.diagnostics-note {
  color: var(--about-muted);
}

dd {
  text-align: end;
  font-variant-numeric: tabular-nums;
}
</style>
