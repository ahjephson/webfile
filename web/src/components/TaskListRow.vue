<script setup lang="ts">
import { computed } from 'vue'

const props = withDefaults(defineProps<{
  as?: 'button' | 'div'
  label?: string
  path: string
  status?: string
  statusClass?: string
  timestamp?: string
  selected?: boolean
  elevated?: boolean
}>(), { as: 'button' })
const title = computed(() => props.label || props.path.split('/').pop() || props.path)
const rowTime = new Intl.DateTimeFormat(undefined, { month: 'short', day: 'numeric', hour: 'numeric', minute: '2-digit', second: '2-digit' })
</script>

<template>
  <component :is="as" :type="as === 'button' ? 'button' : undefined" class="task-list-row block w-full min-w-0 px-3 py-3 text-left"
    :aria-current="selected ? 'true' : undefined">
    <span class="flex min-h-5.5 items-center justify-between gap-2">
      <span class="min-w-0 truncate text-sm font-medium" :title="title">{{ title }}</span>
      <slot name="status">
        <span v-if="status" class="shrink-0 rounded-md px-1.5 py-0.5 text-[0.7rem] capitalize" :class="statusClass" data-task-status>{{ status }}</span>
      </slot>
    </span>
    <span v-if="elevated" class="webfile-status-warning mt-1 inline-block rounded px-1.5 py-0.5 text-xs">Elevated</span>
    <span v-if="path || timestamp" class="task-list-meta mt-1 flex items-baseline gap-2 text-xs">
      <span v-if="path" class="min-w-0 grow truncate" :title="path" data-task-path>{{ path }}</span>
      <time v-if="timestamp" class="ml-auto shrink-0 tabular-nums" :datetime="timestamp">{{ rowTime.format(new Date(timestamp)) }}</time>
    </span>
  </component>
</template>

<style scoped>
button.task-list-row:hover { background: var(--p-content-hover-background); }
button.task-list-row[aria-current="true"] { background: var(--webfile-processing-bg); }
button.task-list-row:focus-visible { outline: 2px solid var(--p-primary-color); outline-offset: -2px; }
.task-list-meta { color: var(--p-text-muted-color); }
</style>
