<script setup lang="ts">
defineProps<{
  label: string
  path: string
  status: string
  statusClass: string
  timestamp?: string
  summary?: string
  selected: boolean
  elevated?: boolean
}>()
const emit = defineEmits<{ select: [] }>()
const completedTime = new Intl.DateTimeFormat(undefined, { month: 'short', day: 'numeric', hour: 'numeric', minute: '2-digit', second: '2-digit' })
</script>

<template>
  <button type="button" class="job-row block w-full px-3 py-2.5 text-left"
    :aria-current="selected ? 'true' : undefined" @click="emit('select')">
    <span class="flex items-start justify-between gap-2">
      <span class="min-w-0 break-words text-sm font-medium">{{ label }}</span>
      <span class="shrink-0 rounded px-1.5 py-0.5 text-xs capitalize" :class="statusClass" data-task-status>{{ status }}</span>
    </span>
    <span v-if="elevated" class="webfile-status-warning mt-1 inline-block rounded px-1.5 py-0.5 text-xs">Elevated</span>
    <span v-if="path" class="job-secondary mt-0.5 block truncate text-xs" :title="path">{{ path }}</span>
    <span v-if="timestamp || summary" class="job-secondary mt-1 flex flex-wrap items-baseline gap-x-2 text-xs">
      <time v-if="timestamp" :datetime="timestamp" class="shrink-0 tabular-nums">{{ completedTime.format(new Date(timestamp)) }}</time>
      <span v-if="summary" class="min-w-0 grow basis-36 truncate" :title="summary">{{ summary }}</span>
    </span>
  </button>
</template>

<style scoped>
.job-row:hover { background: var(--p-content-hover-background); }
.job-row[aria-current='true'] { background: var(--webfile-processing-bg); }
.job-row:focus-visible { outline: 2px solid var(--p-primary-color); outline-offset: -2px; }
.job-secondary { color: var(--p-text-muted-color); }
</style>
