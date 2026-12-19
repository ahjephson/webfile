<script setup lang="ts">
import { computed, ref, useId, watch } from 'vue'
import Button from 'primevue/button'
import InputText from 'primevue/inputtext'
import Password from 'primevue/password'
import Select from 'primevue/select'
import Checkbox from 'primevue/checkbox'
import Dialog from '@/components/AppDialog.vue'
import type { ArchiveFormat, CompressionOptions, SevenZipOptions } from '@/types/files'
import { archiveFormatOptions } from '@/utils/archives'

const props = defineProps<{ visible: boolean; initialName?: string; directory?: string; busy: boolean; defaultFormat: ArchiveFormat }>()
const emit = defineEmits<{
  'update:visible': [value: boolean]
  submit: [filename: string, options: CompressionOptions]
}>()

const id = useId()
const levels = [
  { label: 'Store', value: 0 }, { label: 'Fastest', value: 1 }, { label: 'Fast', value: 3 },
  { label: 'Normal', value: 5 }, { label: 'Maximum', value: 7 }, { label: 'Ultra', value: 9 },
]
const defaultOption = { label: 'Default', value: null }
const methods = [
  defaultOption, { label: 'LZMA2', value: 'LZMA2' }, { label: 'LZMA', value: 'LZMA' },
]
const dictionarySizes = [
  defaultOption, ...[1, 2, 4, 8, 16, 32, 64].map(value => ({ label: `${value} MiB`, value })),
]
const wordSizes = [
  defaultOption, ...[16, 32, 64, 128, 273].map(value => ({ label: String(value), value })),
]
const solidBlockSizes = [
  defaultOption, { label: 'Non-solid', value: 0 },
  { label: '64 MiB', value: 64 }, { label: '256 MiB', value: 256 },
  { label: '1 GiB', value: 1024 }, { label: '4 GiB', value: 4096 },
]
const threadCounts = [
  defaultOption, ...[1, 2, 3, 4, 5, 6, 7, 8].map(value => ({ label: String(value), value })),
]
const name = ref('')
const format = ref<ArchiveFormat>(props.defaultFormat)
const level = ref(5)
const password = ref('')
const confirmation = ref('')
const encryptNames = ref(false)
const method = ref<SevenZipOptions['method'] | null>(null)
const dictionarySize = ref<number | null>(null)
const wordSize = ref<number | null>(null)
const solidBlockSize = ref<number | null>(null)
const threadCount = ref<number | null>(null)
const canTuneSevenZip = computed(() => format.value === '7z' && level.value !== 0)
const canEncrypt = computed(() => format.value === 'zip' || format.value === '7z')
const filename = computed(() => {
  const value = name.value.trim()
  const extension = `.${format.value}`
  return value.toLowerCase().endsWith(extension) ? value : `${value}${extension}`
})
const nameValid = computed(() => {
  const value = name.value.trim()
  return !!value && value !== '.' && value !== '..' && !/[/\\\x00]/.test(value)
})
const passwordValid = computed(() => !canEncrypt.value || (!/[\r\n\x00]/.test(password.value) && new TextEncoder().encode(password.value).length <= 1024))
const passwordsMatch = computed(() => !canEncrypt.value || password.value === confirmation.value)
const showMismatch = computed(() => !!confirmation.value && !passwordsMatch.value)

watch(() => props.visible, visible => {
  password.value = ''
  confirmation.value = ''
  encryptNames.value = false
  if (!visible) return
  name.value = props.initialName ?? 'Archive'
  format.value = props.defaultFormat
  level.value = 5
  method.value = null
  dictionarySize.value = null
  wordSize.value = null
  solidBlockSize.value = null
  threadCount.value = null
})
watch(format, value => {
  if (value !== '7z') encryptNames.value = false
  if (!canEncrypt.value) {
    password.value = ''
    confirmation.value = ''
  }
})
watch(password, value => { if (!value) encryptNames.value = false })

function submit() {
  if (props.busy || !nameValid.value || !passwordValid.value || !passwordsMatch.value) return
  const sevenZip: SevenZipOptions = {
    method: method.value ?? undefined,
    dictionary_mib: dictionarySize.value ?? undefined,
    word_size: wordSize.value ?? undefined,
    solid_block_mib: solidBlockSize.value ?? undefined,
    threads: threadCount.value ?? undefined,
  }
  emit('submit', filename.value, {
    format: format.value,
    level: format.value === 'tar' ? undefined : level.value,
    password: canEncrypt.value ? password.value || undefined : undefined,
    encrypt_names: format.value === '7z' && !!password.value && encryptNames.value,
    seven_zip: canTuneSevenZip.value && Object.values(sevenZip).some(value => value !== undefined) ? sevenZip : undefined,
  })
}
</script>

<template>
  <Dialog :visible="visible" :busy="busy" modal header="Create archive" :style="{ width: 'min(33rem, 94vw)' }" @update:visible="emit('update:visible', $event)">
    <form class="space-y-4" autocomplete="off" @submit.prevent="submit">
      <div class="space-y-2">
        <label :for="`${id}-name`" class="block text-sm font-medium">Archive name</label>
        <InputText :id="`${id}-name`" v-model="name" data-select-on-open autofocus fluid autocomplete="off" :disabled="busy" />
        <p v-if="nameValid" class="break-all text-xs text-zinc-400">{{ directory?.replace(/\/$/, '') }}/{{ filename }}</p>
        <p v-else-if="name" class="webfile-text-error text-xs">Enter a filename without a folder path.</p>
      </div>
      <div class="grid grid-cols-1 gap-3 sm:grid-cols-2">
        <div class="space-y-2">
          <label :for="`${id}-format`" class="block text-sm font-medium">Archive format</label>
          <Select :input-id="`${id}-format`" v-model="format" :options="archiveFormatOptions" option-label="label" option-value="value" aria-label="Archive format" fluid :disabled="busy" />
        </div>
        <div v-if="format !== 'tar'" class="space-y-2">
          <label :for="`${id}-level`" class="block text-sm font-medium">Compression level</label>
          <Select :input-id="`${id}-level`" v-model="level" :options="levels" option-label="label" option-value="value" aria-label="Compression level" fluid :disabled="busy" />
        </div>
      </div>
      <details v-if="visible && canTuneSevenZip" class="rounded-lg border border-zinc-700 px-3 py-2">
        <summary class="cursor-pointer select-none text-sm font-medium">Advanced options</summary>
        <div class="mt-3 grid grid-cols-1 gap-3 sm:grid-cols-2">
          <div class="space-y-2">
            <label :for="`${id}-method`" class="block text-sm">Compression method</label>
            <Select :input-id="`${id}-method`" v-model="method" :options="methods" option-label="label" option-value="value" aria-label="Compression method" placeholder="Default" fluid :disabled="busy" />
          </div>
          <div class="space-y-2">
            <label :for="`${id}-dictionary`" class="block text-sm">Dictionary size</label>
            <Select :input-id="`${id}-dictionary`" v-model="dictionarySize" :options="dictionarySizes" option-label="label" option-value="value" aria-label="Dictionary size" placeholder="Default" fluid :disabled="busy" />
          </div>
          <div class="space-y-2">
            <label :for="`${id}-word-size`" class="block text-sm">Word size</label>
            <Select :input-id="`${id}-word-size`" v-model="wordSize" :options="wordSizes" option-label="label" option-value="value" aria-label="Word size" placeholder="Default" fluid :disabled="busy" />
          </div>
          <div class="space-y-2">
            <label :for="`${id}-solid-block`" class="block text-sm">Solid block size</label>
            <Select :input-id="`${id}-solid-block`" v-model="solidBlockSize" :options="solidBlockSizes" option-label="label" option-value="value" aria-label="Solid block size" placeholder="Default" fluid :disabled="busy" />
          </div>
          <div class="space-y-2">
            <label :for="`${id}-threads`" class="block text-sm">CPU threads</label>
            <Select :input-id="`${id}-threads`" v-model="threadCount" :options="threadCounts" option-label="label" option-value="value" aria-label="CPU threads" placeholder="Default" fluid :disabled="busy" />
          </div>
        </div>
      </details>
      <div v-if="canEncrypt" class="space-y-2">
        <label :for="`${id}-password`" class="block text-sm font-medium">Password <span class="font-normal text-zinc-400">(optional)</span></label>
        <Password :input-id="`${id}-password`" v-model="password" fluid toggle-mask :feedback="false" :disabled="busy" :input-props="{ autocomplete: 'new-password' }" />
        <p v-if="!passwordValid" class="webfile-text-error text-xs">Use a single-line password of up to 1024 bytes.</p>
        <label :for="`${id}-confirm-password`" class="block text-sm font-medium">Confirm password</label>
        <Password :input-id="`${id}-confirm-password`" v-model="confirmation" fluid toggle-mask :feedback="false" :disabled="busy" :invalid="showMismatch" :input-props="{ autocomplete: 'new-password', 'aria-describedby': showMismatch ? `${id}-password-mismatch` : undefined }" />
        <p v-if="showMismatch" :id="`${id}-password-mismatch`" role="alert" class="webfile-text-error text-xs">Passwords do not match.</p>
        <p v-if="format === 'zip' && password" class="text-xs text-zinc-400">AES-256 protects the file contents. Filenames remain visible.</p>
        <label v-if="format === '7z'" class="flex items-center gap-2 text-sm">
          <Checkbox v-model="encryptNames" binary :disabled="busy || !password" :input-id="`${id}-encrypt`" /> Encrypt filenames
        </label>
      </div>
      <div class="flex justify-end gap-2">
        <Button data-dialog-cancel label="Cancel" severity="secondary" text :disabled="busy" @click="emit('update:visible', false)" />
        <Button data-dialog-primary label="Create archive" type="submit" :loading="busy" :disabled="busy || !nameValid || !passwordValid || !passwordsMatch" />
      </div>
    </form>
  </Dialog>
</template>
