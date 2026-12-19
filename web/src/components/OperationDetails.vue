<script setup lang="ts">
import { computed } from 'vue'
import type { FileOperation } from '@/types/files'

const props = defineProps<{
  operation: FileOperation
  showResult?: boolean
}>()

const sources = computed(() => {
  const { kind, sources } = props.operation
  if (['copy', 'move', 'compress'].includes(kind) && sources && sources.length > 1) return sources
  return []
})
</script>

<template>
  <details v-if="sources.length || operation.skipped_sources?.length || operation.destination || (showResult && operation.message)" class="text-xs text-zinc-500">
    <summary class="cursor-pointer select-none">Details</summary>
    <dl class="mt-2 space-y-1">
      <div v-if="showResult && operation.message"><dt class="inline font-medium text-zinc-400">Result:</dt> <dd class="inline">{{ operation.message }}</dd></div>
      <div v-if="sources.length">
        <dt class="font-medium text-zinc-400">Sources</dt>
        <dd>
          <ul class="list-disc space-y-0.5 pl-4 text-zinc-400">
            <li v-for="(source, index) in sources" :key="index" class="whitespace-pre-wrap break-words">{{ source }}</li>
          </ul>
        </dd>
      </div>
      <div v-if="operation.destination"><dt class="inline font-medium text-zinc-400">Destination:</dt> <dd class="inline break-all">{{ operation.destination }}</dd></div>
      <div v-if="operation.skipped_sources?.length">
        <dt class="font-medium text-zinc-400">Skipped items</dt>
        <dd>
          <ul class="list-disc space-y-0.5 pl-4 text-zinc-400">
            <li v-for="(source, index) in operation.skipped_sources" :key="index" class="whitespace-pre-wrap break-words">{{ source }}</li>
          </ul>
        </dd>
      </div>
    </dl>
  </details>
</template>
