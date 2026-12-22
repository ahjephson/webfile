<script setup lang="ts">
import { computed } from 'vue'
import Button from 'primevue/button'
import Dialog from '@/components/AppDialog.vue'
import FolderSizeDiagnostics from '@/components/FolderSizeDiagnostics.vue'
import type { HealthStatus } from '@/api/client'
import { appPath } from '@/base'

const props = defineProps<{ visible: boolean; build: HealthStatus | null; elevated: boolean }>()
const emit = defineEmits<{ 'update:visible': [value: boolean] }>()
const dateFormat = new Intl.DateTimeFormat(undefined, {
  dateStyle: 'medium',
  timeStyle: 'short',
  timeZone: 'UTC',
})
const buildDate = computed(() => {
  const timestamp = Date.parse(props.build?.build_date ?? '')
  return Number.isNaN(timestamp) ? null : `${dateFormat.format(timestamp)} UTC`
})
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
    <div class="about">
      <header class="about-hero">
        <div class="about-logo">
          <img :src="appPath('favicon.svg')" alt="" width="48" height="48" />
        </div>
        <div class="about-identity">
          <h2>WebFile</h2>
          <p>A self-hosted file manager</p>
        </div>
      </header>

      <dl v-if="build" class="about-build" aria-label="Build details">
        <div>
          <dt>Version</dt>
          <dd>{{ build.version }}</dd>
        </div>
        <div>
          <dt>Commit</dt>
          <dd><code>{{ build.commit === 'unknown' ? 'Unknown' : build.commit.slice(0, 7) }}</code></dd>
        </div>
        <div>
          <dt>Built</dt>
          <dd><time v-if="buildDate" :datetime="build.build_date">{{ buildDate }}</time><span v-else>Unknown</span></dd>
        </div>
      </dl>

      <a class="about-support" href="https://github.com/ahjephson/webfile/issues" target="_blank" rel="noopener noreferrer">
        <span class="about-action-icon pi pi-github" aria-hidden="true" />
        <span class="about-support-label">Support and issue tracker</span>
        <span class="about-external pi pi-external-link" aria-hidden="true" />
      </a>
      <FolderSizeDiagnostics v-if="visible" :key="String(elevated)" />
    </div>
    <template #footer>
      <Button data-dialog-cancel label="Close" severity="secondary" text @click="emit('update:visible', false)" />
    </template>
  </Dialog>
</template>

<style scoped>
.about {
  --about-border: #3f3a31;
  --about-surface: #211f1c;
  --about-hover: #302a21;
  --about-ink: #faf5e9;
  --about-muted: #c7b89e;
  --about-accent: #f7be48;
  --about-icon-surface: #3b2d16;
  --about-grid: rgb(251 191 36 / 11%);
  --about-hero-end: #342816;
  display: grid;
  gap: 0.65rem;
  color: var(--about-ink);
}

:global(.webfile-light .about) {
  --about-border: #e6d8bd;
  --about-surface: #fffdfa;
  --about-hover: #fff5df;
  --about-ink: #2d2417;
  --about-muted: #6e5b3d;
  --about-accent: #81510c;
  --about-icon-surface: #f8ead0;
  --about-grid: rgb(159 105 26 / 13%);
  --about-hero-end: #faebcd;
}

.about-hero {
  position: relative;
  isolation: isolate;
  display: flex;
  align-items: center;
  gap: clamp(0.85rem, 4vw, 1.35rem);
  overflow: hidden;
  min-height: 9rem;
  padding: clamp(1rem, 4vw, 1.6rem);
  border: 1px solid var(--about-border);
  border-radius: 0.9rem;
  background: linear-gradient(110deg, var(--about-surface) 15%, var(--about-hero-end));
}

.about-hero::after {
  position: absolute;
  z-index: -1;
  inset: 0;
  background-image: linear-gradient(var(--about-grid) 1px, transparent 1px),
    linear-gradient(90deg, var(--about-grid) 1px, transparent 1px);
  background-size: 18px 18px;
  mask-image: linear-gradient(90deg, transparent 48%, black);
  content: '';
}

.about-logo {
  display: grid;
  flex: none;
  width: clamp(3.25rem, 14vw, 4.5rem);
  aspect-ratio: 1;
  place-items: center;
  border: 1px solid #624722;
  border-radius: 1rem;
  background: linear-gradient(145deg, #3e2f18, #241d13);
  box-shadow: 0 6px 16px rgb(30 21 9 / 22%);
}

.about-logo img {
  width: 66%;
  height: auto;
}

.about-identity h2 {
  font-size: clamp(1.85rem, 7vw, 2.65rem);
  font-weight: 750;
  line-height: 1.05;
  letter-spacing: -0.05em;
}

.about-identity p {
  margin-top: 0.35rem;
  color: var(--about-muted);
  font-size: 0.875rem;
}

.about-build {
  display: grid;
  grid-template-columns: minmax(3.5rem, 0.65fr) minmax(0, 1fr) minmax(0, 1.35fr);
  border: 1px solid var(--about-border);
  border-radius: 0.75rem;
  background: var(--about-surface);
}

.about-build > div {
  min-width: 0;
  padding: 0.75rem;
}

.about-build > div + div {
  border-inline-start: 1px solid var(--about-border);
}

.about-build dt {
  color: var(--about-muted);
  font-size: 0.75rem;
}

.about-build dd {
  margin-top: 0.25rem;
  overflow-wrap: anywhere;
  font-size: 0.8125rem;
  font-variant-numeric: tabular-nums;
}

.about-support {
  display: flex;
  align-items: center;
  gap: 0.75rem;
  min-height: 3.1rem;
  padding: 0.5rem 0.75rem;
  border: 1px solid var(--about-border);
  border-radius: 0.75rem;
  background: var(--about-surface);
}

.about-support:hover {
  background: var(--about-hover);
}

.about-support:focus-visible {
  outline: 2px solid var(--about-accent);
  outline-offset: 2px;
}

.about-action-icon {
  display: grid;
  flex: none;
  width: 1.85rem;
  aspect-ratio: 1;
  place-items: center;
  border-radius: 0.5rem;
  background: var(--about-icon-surface);
  color: var(--about-accent);
}

.about-support-label {
  flex: 1;
  font-size: 0.875rem;
  font-weight: 600;
}

.about-external {
  color: var(--about-muted);
  font-size: 0.75rem;
}

@media (max-width: 380px) {
  .about-build {
    grid-template-columns: minmax(0, 0.75fr) minmax(0, 1.25fr);
  }

  .about-build > div:last-child {
    grid-column: 1 / -1;
    border-top: 1px solid var(--about-border);
    border-inline-start: 0;
  }
}
</style>
