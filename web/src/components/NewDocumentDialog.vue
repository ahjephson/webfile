<script setup lang="ts">
import { ref, watch } from 'vue'
import Button from 'primevue/button'
import Dialog from '@/components/AppDialog.vue'
import InputText from 'primevue/inputtext'

const props = defineProps<{
  visible: boolean
}>()

const emit = defineEmits<{
  'update:visible': [value: boolean]
  create: [name: string]
}>()

const name = ref('')
let submittedName = ''

watch(() => props.visible, visible => {
  if (visible) name.value = ''
})

function submit() {
  if (!props.visible || !name.value) return
  submittedName = name.value
  emit('update:visible', false)
}

function openEditor() {
  if (!submittedName) return
  const filename = submittedName
  submittedName = ''
  emit('create', filename)
}
</script>

<template>
  <Dialog
    :visible="visible"
    modal
    header="New document"
    :style="{ width: 'min(32rem, 92vw)' }"
    @update:visible="emit('update:visible', $event)"
    @after-hide="openEditor"
  >
    <form class="space-y-4" @submit.prevent="submit">
      <div class="space-y-2">
        <label for="new-document-name" class="block text-sm font-medium">Filename</label>
        <InputText
          id="new-document-name"
          v-model="name"
          autofocus
          fluid
          placeholder="notes.txt, LICENSE, app.conf…"
          autocomplete="off"
        />
        <p class="text-xs text-zinc-400">
          The complete filename is yours — extensions are optional and may be custom.
        </p>
      </div>
      <div class="flex justify-end gap-2">
        <Button data-dialog-cancel label="Cancel" severity="secondary" text @click="emit('update:visible', false)" />
        <Button data-dialog-primary label="Open editor" type="submit" :disabled="!name" />
      </div>
    </form>
  </Dialog>
</template>
