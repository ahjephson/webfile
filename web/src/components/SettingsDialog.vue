<script setup lang="ts">
import { ref, watch } from 'vue'
import Button from 'primevue/button'
import Dialog from '@/components/AppDialog.vue'
import InputNumber from 'primevue/inputnumber'
import Select from 'primevue/select'
import ToggleSwitch from 'primevue/toggleswitch'
import { api } from '@/api/client'
import type { UserPreferences } from '@/preferences'
import { archiveFormatOptions } from '@/utils/archives'

const props = defineProps<{
  visible: boolean
  preferences: UserPreferences
  saving: boolean
  workerScope: string
}>()

const emit = defineEmits<{
  'update:visible': [value: boolean]
  save: [preferences: UserPreferences, managedSizes?: { scope: string; enabled: boolean }]
}>()

const draft = ref<UserPreferences>({ ...props.preferences, thumbnails: { ...props.preferences.thumbnails } })
const savedManagedSizes = ref<{ scope: string; enabled: boolean }>()
const managedSizeEnabled = ref(false)
const managedSizeLoadError = ref(false)
const managedSizeScopeChanged = ref(false)
const themeOptions = [
  { label: 'System', value: 'system' },
  { label: 'Light', value: 'light' },
  { label: 'Dark', value: 'dark' },
]
const viewOptions = [
  { label: 'List', value: 'list' },
  { label: 'Grid', value: 'grid' },
]
const gridOptions = [
  { label: 'Small', value: 'small' },
  { label: 'Medium', value: 'medium' },
  { label: 'Large', value: 'large' },
]
const toolbarOptions = [
  { label: 'Compact', value: 'compact' },
  { label: 'Rich', value: 'rich' },
]
const chunkOptions = [
  { label: '1 MiB', value: 1 },
  { label: '4 MiB', value: 4 },
  { label: '16 MiB', value: 16 },
  { label: '64 MiB', value: 64 },
]
const extractExistingOptions = [
  { label: 'Skip existing files', value: 'skip' },
  { label: 'Overwrite existing files', value: 'overwrite' },
]

watch([() => props.visible, () => props.workerScope], ([visible, scope], [wasVisible], onCleanup) => {
  if (!visible) return
  if (!wasVisible) {
    draft.value = { ...props.preferences, thumbnails: { ...props.preferences.thumbnails } }
    managedSizeScopeChanged.value = false
  } else if (savedManagedSizes.value && savedManagedSizes.value.enabled !== managedSizeEnabled.value) {
    managedSizeScopeChanged.value = true
  }
  savedManagedSizes.value = undefined
  managedSizeEnabled.value = false
  managedSizeLoadError.value = false
  const request = new AbortController()
  onCleanup(() => request.abort())
  void api.managedSizeSettings(scope, request.signal).then(settings => {
    if (request.signal.aborted) return
    savedManagedSizes.value = { scope, enabled: settings.enabled }
    managedSizeEnabled.value = settings.enabled
  }).catch(() => {
    if (!request.signal.aborted) managedSizeLoadError.value = true
  })
})

function close() {
  if (props.saving) return
  emit('update:visible', false)
}

function save() {
  if (props.saving) return
  const saved = savedManagedSizes.value
  const managedSizes = saved && saved.enabled !== managedSizeEnabled.value
    ? { scope: saved.scope, enabled: managedSizeEnabled.value }
    : undefined
  emit('save', { ...draft.value, thumbnails: { ...draft.value.thumbnails } }, managedSizes)
}
</script>

<template>
  <Dialog
    :busy="saving"
    :visible="visible"
    modal
    header="Settings"
    :style="{ width: 'min(48rem, 96vw)' }"
    :content-style="{ maxHeight: 'min(72vh, 46rem)', overflow: 'auto' }"
    @update:visible="emit('update:visible', $event)"
  >
    <div class="space-y-6">
      <section aria-labelledby="appearance-settings-heading">
        <h2 id="appearance-settings-heading" class="mb-1 text-sm font-semibold text-zinc-100">Appearance</h2>
        <p class="mb-3 text-xs text-zinc-500">Defaults used when WebFile opens.</p>
        <div class="webfile-section-list rounded-lg border border-zinc-800">
          <label class="settings-row">
            <span><strong>Theme</strong><small>Follow the device or choose a fixed theme.</small></span>
            <Select v-model="draft.theme" :options="themeOptions" option-label="label" option-value="value" aria-label="Theme" />
          </label>
          <label class="settings-row">
            <span><strong>Default view</strong><small>Open folders as a list or grid.</small></span>
            <Select v-model="draft.view_mode" :options="viewOptions" option-label="label" option-value="value" aria-label="Default view" />
          </label>
          <label class="settings-row" :class="{ 'opacity-50': draft.view_mode !== 'grid' }">
            <span><strong>Grid tile size</strong><small>Initial tile size for grid view.</small></span>
            <Select v-model="draft.grid_size" :options="gridOptions" option-label="label" option-value="value" aria-label="Grid tile size" :disabled="draft.view_mode !== 'grid'" />
          </label>
          <label class="settings-row">
            <span><strong>Show dotfiles</strong><small>Include names beginning with a dot.</small></span>
            <ToggleSwitch v-model="draft.show_hidden" aria-label="Show dotfiles by default" />
          </label>
          <label class="settings-row">
            <span><strong>Hide inaccessible files and folders</strong><small>Exclude files you cannot read and folders you cannot open.</small></span>
            <ToggleSwitch v-model="draft.hide_inaccessible" aria-label="Hide inaccessible files and folders" />
          </label>
        </div>
      </section>

      <section aria-labelledby="thumbnail-settings-heading">
        <h2 id="thumbnail-settings-heading" class="mb-1 text-sm font-semibold text-zinc-100">Thumbnails</h2>
        <p class="mb-3 text-xs text-zinc-500">Generation limits for your account. Changes apply to new work; disabling video thumbnails also cancels queued and running video generation. Cache storage is managed by the server administrator.</p>
        <div class="webfile-section-list rounded-lg border border-zinc-800">
          <label class="settings-row">
            <span><strong>Image thumbnails</strong><small>Show image previews in grid view.</small></span>
            <ToggleSwitch v-model="draft.thumbnails.images_enabled" aria-label="Image thumbnails" />
          </label>
          <label class="settings-row">
            <span><strong>Concurrent image thumbnails</strong><small>Number generated at once, from 1 to 32.</small></span>
            <InputNumber v-model="draft.thumbnails.image_workers" :min="1" :max="32" :allow-empty="false" :disabled="!draft.thumbnails.images_enabled" show-buttons input-class="w-20" aria-label="Concurrent image thumbnails" />
          </label>
          <label class="settings-row">
            <span><strong>Video thumbnails</strong><small>Generate video previews. Turn off to avoid thumbnail video processes.</small></span>
            <ToggleSwitch v-model="draft.thumbnails.videos_enabled" aria-label="Video thumbnails" />
          </label>
          <label class="settings-row">
            <span><strong>Generate video thumbnails in the background</strong><small>Prepare previews after WebFile changes and scan accessible folders for changes made elsewhere.</small></span>
            <ToggleSwitch v-model="draft.thumbnails.scan_video_thumbnails" :disabled="!draft.thumbnails.videos_enabled" aria-label="Generate video thumbnails in the background" />
          </label>
          <label class="settings-row">
            <span><strong>Concurrent video thumbnails</strong><small>Use 1 on slower machines or increase for faster machines, up to 32.</small></span>
            <InputNumber v-model="draft.thumbnails.video_workers" :min="1" :max="32" :allow-empty="false" :disabled="!draft.thumbnails.videos_enabled" show-buttons input-class="w-20" aria-label="Concurrent video thumbnails" />
          </label>
          <label class="settings-row">
            <span><strong>Threads per video process</strong><small>Processing threads per video, from 1 to 32.</small></span>
            <InputNumber v-model="draft.thumbnails.video_ffmpeg_threads" :min="1" :max="32" :allow-empty="false" :disabled="!draft.thumbnails.videos_enabled" show-buttons input-class="w-20" aria-label="Threads per video process" />
          </label>
          <label class="settings-row">
            <span><strong>Video timeout</strong><small>Maximum generation time per video, from 1 to 3600 seconds.</small></span>
            <InputNumber v-model="draft.thumbnails.video_timeout_seconds" :min="1" :max="3600" :allow-empty="false" :disabled="!draft.thumbnails.videos_enabled" suffix=" s" show-buttons input-class="w-20" aria-label="Video thumbnail timeout" />
          </label>
          <label class="settings-row">
            <span><strong>Maximum queued videos</strong><small>Waiting videos per account, from 1 to 10,000.</small></span>
            <InputNumber v-model="draft.thumbnails.max_queued" :min="1" :max="10000" :allow-empty="false" :disabled="!draft.thumbnails.videos_enabled" show-buttons input-class="w-20" aria-label="Maximum queued videos" />
          </label>
        </div>
      </section>

      <section aria-labelledby="folder-size-settings-heading">
        <h2 id="folder-size-settings-heading" class="mb-3 text-sm font-semibold text-zinc-100">Folder sizes</h2>
        <div class="webfile-section-list rounded-lg border border-zinc-800">
          <label class="settings-row">
            <span>
              <strong>Automatically refresh folder sizes</strong>
              <small>Keep folders and their subfolders up to date after you use Calculate size.</small>
            </span>
            <ToggleSwitch v-model="managedSizeEnabled" :disabled="!savedManagedSizes || saving"
              aria-label="Automatically refresh folder sizes" />
          </label>
        </div>
        <p v-if="managedSizeLoadError" role="status" class="mt-2 text-xs webfile-text-error">Could not load the automatic refresh setting.</p>
        <p v-else-if="managedSizeScopeChanged" role="status" class="mt-2 text-xs text-zinc-400">The background worker changed. Review the automatic refresh setting again.</p>
      </section>

      <section aria-labelledby="editor-settings-heading">
        <h2 id="editor-settings-heading" class="mb-1 text-sm font-semibold text-zinc-100">Editor</h2>
        <p class="mb-3 text-xs text-zinc-500">Defaults applied each time an editor is opened.</p>
        <div class="webfile-section-list rounded-lg border border-zinc-800">
          <label class="settings-row">
            <span><strong>Word wrap</strong><small>Wrap long lines to the editor width.</small></span>
            <ToggleSwitch v-model="draft.editor_word_wrap" aria-label="Word wrap by default" />
          </label>
          <label class="settings-row">
            <span><strong>Font size</strong><small>Editor text size from 10 to 28 pixels.</small></span>
            <InputNumber v-model="draft.editor_font_size" :min="10" :max="28" :step="1" suffix=" px" show-buttons input-class="w-20" aria-label="Editor font size" />
          </label>
          <label class="settings-row">
            <span><strong>Line numbers</strong><small>Show line numbers in the gutter.</small></span>
            <ToggleSwitch v-model="draft.editor_line_numbers" aria-label="Show line numbers by default" />
          </label>
          <label class="settings-row">
            <span><strong>Whitespace</strong><small>Render spaces and tabs.</small></span>
            <ToggleSwitch v-model="draft.editor_show_whitespace" aria-label="Show whitespace by default" />
          </label>
          <label class="settings-row">
            <span><strong>Minimap</strong><small>Show the document overview.</small></span>
            <ToggleSwitch v-model="draft.editor_minimap" aria-label="Show minimap by default" />
          </label>
          <label class="settings-row">
            <span><strong>Toolbar</strong><small>Open with compact or extended editor controls.</small></span>
            <Select v-model="draft.editor_toolbar" :options="toolbarOptions" option-label="label" option-value="value" aria-label="Default editor toolbar" />
          </label>
          <label class="settings-row">
            <span><strong>Markdown preview</strong><small>Open Markdown files with the preview pane visible.</small></span>
            <ToggleSwitch v-model="draft.editor_markdown_preview" aria-label="Markdown preview by default" />
          </label>
        </div>
      </section>

      <section aria-labelledby="transfer-settings-heading">
        <h2 id="transfer-settings-heading" class="mb-1 text-sm font-semibold text-zinc-100">Transfers</h2>
        <div class="webfile-section-list rounded-lg border border-zinc-800">
          <label class="settings-row">
            <span><strong>Copy chunk size</strong><small>Smaller chunks update progress and cancellation more frequently.</small></span>
            <Select v-model="draft.copy_chunk_mib" :options="chunkOptions" option-label="label" option-value="value" aria-label="Copy chunk size" />
          </label>
          <label class="settings-row">
            <span><strong>Skip missing items</strong><small>Continue copying or moving when a source has disappeared. Turn this off to ask each time.</small></span>
            <ToggleSwitch v-model="draft.skip_missing_sources" aria-label="Skip missing items" />
          </label>
        </div>
      </section>

      <section aria-labelledby="archive-settings-heading">
        <h2 id="archive-settings-heading" class="mb-3 text-sm font-semibold text-zinc-100">Archives</h2>
        <div class="webfile-section-list rounded-lg border border-zinc-800">
          <label class="settings-row">
            <span><strong>Default archive format</strong><small>Preselected when creating an archive.</small></span>
            <Select v-model="draft.compress_default_format" :options="archiveFormatOptions" option-label="label" option-value="value" aria-label="Default archive format" />
          </label>
          <label class="settings-row">
            <span><strong>Existing files when extracting</strong><small>Skip existing files by default, or replace regular files with extracted versions.</small></span>
            <Select v-model="draft.extract_existing_files" :options="extractExistingOptions" option-label="label" option-value="value" aria-label="Existing files when extracting" />
          </label>
          <label class="settings-row">
            <span><strong>Delete archive after extraction</strong><small>Delete the source archive after successful extraction. Keep it if extraction fails, is cancelled, or skips existing files.</small></span>
            <ToggleSwitch v-model="draft.extract_delete_archive" aria-label="Delete archive after extraction" />
          </label>
        </div>
      </section>
    </div>

    <template #footer>
      <div class="flex justify-end gap-2">
        <Button data-dialog-cancel label="Cancel" severity="secondary" text :disabled="saving" @click="close" />
        <Button data-dialog-primary :disabled="saving" label="Save settings" icon="pi pi-check" :loading="saving" @click="save" />
      </div>
    </template>
  </Dialog>
</template>

<style scoped>
.settings-row {
  display: grid;
  grid-template-columns: minmax(0, 1fr) minmax(8rem, 12rem);
  align-items: center;
  gap: 1rem;
  padding: 0.75rem;
}

.settings-row > span {
  min-width: 0;
}

.settings-row strong,
.settings-row small {
  display: block;
}

.settings-row strong {
  font-size: 0.8125rem;
  font-weight: 500;
}

.settings-row small {
  margin-top: 0.125rem;
  color: #71717a;
  font-size: 0.75rem;
  line-height: 1rem;
}

@media (max-width: 36rem) {
  .settings-row {
    grid-template-columns: minmax(0, 1fr);
    gap: 0.5rem;
  }
}
</style>
