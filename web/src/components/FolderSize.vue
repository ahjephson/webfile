<script setup lang="ts">
import { computed } from 'vue'
import type { FolderSizeStaleReason } from '@/types/files'

const props = defineProps<{ text: string; incomplete?: boolean; staleReason?: FolderSizeStaleReason; managed?: boolean; needsAttention?: boolean }>()

const reasons = {
  changed: 'A filesystem change may have affected this total.',
  age: 'This total has not been recalculated recently.',
  refresh_failed: 'The last refresh failed. This total may be out of date.',
  restored: 'Restored from before WebFile restarted. Recalculate to verify this total.',
}

const hint = computed(() => [
  !props.managed && props.staleReason && reasons[props.staleReason],
  props.incomplete && 'Some items could not be accessed and were excluded from the total.',
  props.managed && props.needsAttention && !props.incomplete && 'Automatic size refresh needs attention. See Jobs for details.',
].filter(Boolean).join(' '))
</script>

<template>
  <span>
    <span v-if="hint" v-tooltip.top="hint" tabindex="0" :title="hint" :aria-label="`${text}. ${hint}`" class="inline-flex items-center gap-1" :class="{ 'text-yellow-500': incomplete || needsAttention }">
      {{ text }}<i v-if="staleReason && !managed" class="pi pi-clock text-xs" aria-hidden="true" /><i v-if="incomplete || needsAttention" class="pi pi-exclamation-triangle text-xs" aria-hidden="true" />
    </span>
    <template v-else>{{ text }}</template>
  </span>
</template>
