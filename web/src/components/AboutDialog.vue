<script setup lang="ts">
import Button from 'primevue/button'
import Dialog from '@/components/AppDialog.vue'
import FolderSizeDiagnostics from '@/components/FolderSizeDiagnostics.vue'
import type { HealthStatus } from '@/api/client'

defineProps<{ visible: boolean; build: HealthStatus | null; elevated: boolean }>()
const emit = defineEmits<{ 'update:visible': [value: boolean] }>()
</script>

<template>
  <Dialog
    :visible="visible"
    header="About WebFile"
    modal
    :style="{ width: 'min(36rem, 96vw)' }"
    :content-style="{ maxHeight: '72vh', overflow: 'auto' }"
    @update:visible="emit('update:visible', $event)"
  >
    <div class="mb-4">
      <p v-if="build" class="break-words text-sm">WebFile {{ build.version }} · commit {{ build.commit }} · built {{ build.build_date }}</p>
      <a href="https://github.com/ahjephson/webfile/issues" target="_blank" rel="noopener noreferrer" class="mt-2 inline-block text-sm text-zinc-300 underline underline-offset-2">Support and issue tracker</a>
    </div>
    <FolderSizeDiagnostics v-if="visible" :key="String(elevated)" />
    <template #footer>
      <Button data-dialog-cancel label="Close" severity="secondary" text @click="emit('update:visible', false)" />
    </template>
  </Dialog>
</template>
