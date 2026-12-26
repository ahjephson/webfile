<script setup lang="ts">
import { ref, watch } from 'vue'
import Button from 'primevue/button'
import Checkbox from 'primevue/checkbox'
import AppDialog from './AppDialog.vue'
import { confirmation } from '@/composables/useAppConfirm'

const busy = ref(false)
const error = ref('')
const acknowledged = ref(false)
watch(confirmation, () => { acknowledged.value = false }, { flush: 'sync' })

function cancel() {
  if (!busy.value) { confirmation.value = null; error.value = '' }
}
async function accept() {
  if (busy.value || !confirmation.value || (confirmation.value.acknowledgement && !acknowledged.value)) return
  busy.value = true
  error.value = ''
  try {
    if (await confirmation.value.accept() !== false) confirmation.value = null
  } catch (err) {
    error.value = err instanceof Error ? err.message : String(err)
  } finally {
    busy.value = false
  }
}
</script>

<template>
  <AppDialog :visible="!!confirmation" :header="confirmation?.header" :busy="busy" modal confirmation role="alertdialog"
    :style="{ width: 'min(34rem, 92vw)' }" @update:visible="cancel">
    <div class="flex items-center gap-3"><i v-if="confirmation?.icon" :class="confirmation.icon" aria-hidden="true" /><p>{{ confirmation?.message }}</p></div>
    <label v-if="confirmation?.acknowledgement" class="mt-4 flex items-start gap-2 text-sm">
      <Checkbox v-model="acknowledged" binary :disabled="busy" />
      <span>{{ confirmation.acknowledgement }}</span>
    </label>
    <p v-if="error" role="alert" class="webfile-text-error mt-3">{{ error }}</p>
    <template #footer>
      <Button data-dialog-cancel :label="confirmation?.rejectLabel" severity="secondary" :disabled="busy" @click="cancel" />
      <Button data-dialog-primary :label="confirmation?.acceptLabel" :severity="confirmation?.acceptProps?.severity" :loading="busy"
        :disabled="busy || (!!confirmation?.acknowledgement && !acknowledged)" @click="accept" />
    </template>
  </AppDialog>
</template>
