<script setup lang="ts">
import { computed, ref, watch } from 'vue'
import { archiveFolderName } from '@/utils/archives'
import type { FileEntry } from '@/types/files'
import Button from 'primevue/button'
import Dialog from '@/components/AppDialog.vue'
import InputText from 'primevue/inputtext'
import DestinationDialog from '@/components/DestinationDialog.vue'

const props = defineProps<{
  visible: boolean
  archives: Pick<FileEntry, 'name' | 'path'>[]
  currentFolder: string
  busy?: boolean
  existingFiles: 'skip' | 'overwrite'
  showHidden: boolean
  hideInaccessible: boolean
  deleteArchive: boolean
}>()

const emit = defineEmits<{
  'update:visible': [value: boolean]
  extract: [destination: string | null]
}>()

const destination = ref('')
const browseVisible = ref(false)
const besideArchives = ref(false)
const archiveFolders = computed(() => props.archives.map(({ path }) => path.slice(0, path.lastIndexOf('/')) || '/'))
const differentSourceFolders = computed(() => new Set(archiveFolders.value).size > 1)
const canExtract = computed(() => besideArchives.value || Boolean(destination.value.trim()))
const title = computed(() => props.archives.length === 1 ? props.archives[0].name : `${props.archives.length} archives`)
const outputPaths = computed(() => {
  if (!canExtract.value) return []
  return props.archives.map(({ name }, index) => {
    const folder = besideArchives.value ? archiveFolders.value[index] : destination.value.trim()
    const parts: string[] = []
    for (const part of `${folder}/${archiveFolderName(name)}`.split('/')) {
      if (part === '..') parts.pop()
      else if (part && part !== '.') parts.push(part)
    }
    return `/${parts.join('/')}`
  })
})

watch(() => props.visible, visible => {
  browseVisible.value = false
  if (visible) {
    besideArchives.value = differentSourceFolders.value
    destination.value = differentSourceFolders.value ? props.currentFolder : archiveFolders.value[0] ?? props.currentFolder
  }
})

function submit() {
  if (!props.busy && canExtract.value) emit('extract', besideArchives.value ? null : destination.value.trim())
}

function selectDestination(path: string) {
  destination.value = path
  browseVisible.value = false
}
</script>

<template>
  <Dialog
    :busy="busy"
    :confirmation="besideArchives"
    :visible="visible"
    modal
    :header="`Extract ${title}`"
    :style="{ width: 'min(34rem, 92vw)' }"
    @update:visible="emit('update:visible', $event)"
  >
    <form class="space-y-4" @submit.prevent="submit">
      <fieldset v-if="differentSourceFolders" class="flex flex-wrap gap-x-5 gap-y-2 text-sm" :disabled="busy">
        <legend class="mb-2 font-medium">Destination</legend>
        <label class="flex items-center gap-2">
          <input v-model="besideArchives" type="radio" name="extract-destination-mode" :value="true" />
          Beside each archive
        </label>
        <label class="flex items-center gap-2">
          <input v-model="besideArchives" type="radio" name="extract-destination-mode" :value="false" />
          One destination folder
        </label>
      </fieldset>
      <div v-if="!besideArchives" class="space-y-2">
        <label for="extract-destination" class="block text-sm font-medium">Destination folder</label>
        <div class="flex gap-2">
          <InputText id="extract-destination" v-model="destination" class="min-w-0 flex-1" autocomplete="off" :disabled="busy" />
          <Button label="Browse…" icon="pi pi-folder-open" severity="secondary" :disabled="busy" @click="browseVisible = true" />
        </div>
      </div>
      <section v-if="outputPaths.length" aria-label="Extraction folders" class="space-y-2 rounded-lg border border-zinc-700 bg-zinc-900/50 p-3">
        <p class="text-sm font-medium">{{ outputPaths.length === 1 ? 'Extract into folder' : 'Extract into folders' }}</p>
        <ul class="space-y-1 text-sm text-zinc-300">
          <li v-for="(path, index) in outputPaths" :key="index" class="flex items-start gap-2"><i class="pi pi-folder mt-0.5 shrink-0" aria-hidden="true" /><span class="break-all">{{ path }}</span></li>
        </ul>
      </section>
      <p class="text-xs text-zinc-400">
        Each archive will be extracted into its own named folder. Existing regular files will be
        {{ existingFiles === 'overwrite' ? 'overwritten' : 'skipped' }}. Encrypted archives request a password when they reach the front of the queue.
      </p>
      <p v-if="deleteArchive" class="text-xs text-zinc-400">Source archives will be deleted after successful extraction. Archives are kept if any files are skipped.</p>
      <div class="flex justify-end gap-2">
        <Button data-dialog-cancel label="Cancel" severity="secondary" text :disabled="busy" @click="emit('update:visible', false)" />
        <Button data-dialog-primary label="Extract" type="submit" :loading="busy" :disabled="busy || !canExtract" />
      </div>
    </form>
  </Dialog>
  <DestinationDialog
    v-model:visible="browseVisible"
    mode="select"
    :count="archives.length"
    :initial-path="destination.trim() || currentFolder"
    :show-hidden="showHidden"
    :hide-inaccessible="hideInaccessible"
    @submit="selectDestination"
  />
</template>
