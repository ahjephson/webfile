<script setup lang="ts">
import { computed, defineAsyncComponent, ref, shallowRef, watch, type CSSProperties } from 'vue'
import Button from 'primevue/button'
import { api } from '@/api/client'
import type { DocumentPreviewData, PreviewCellStyle } from '@/types/files'

const props = defineProps<{ path: string; kind: 'spreadsheet' | 'document' }>()
const WorksheetChart = defineAsyncComponent(() => import('@/components/WorksheetChart.vue'))
const sheet = ref(0)
const view = ref<'cells' | 'charts'>('cells')
const attempt = ref(0)
const data = shallowRef<DocumentPreviewData>()
const loading = ref(true)
const error = ref('')
const workbook = computed(() => !!data.value?.sheets?.length)
const chartCount = computed(() => data.value?.charts?.length ?? 0)
const columns = computed(() => Math.max(
  0, ...(data.value?.rows ?? []).map(row => row.length), ...(data.value?.merges ?? []).map(merge => merge.column + merge.columns),
))
const showingCharts = computed(() => chartCount.value > 0 && (view.value === 'charts' || columns.value === 0))
const grid = computed(() => {
  const merges = new Map<number, { rows: number; columns: number }>()
  const covered = new Set<number>()
  const width = columns.value
  for (const merge of data.value?.merges ?? []) {
    const anchor = merge.row * width + merge.column
    merges.set(anchor, merge)
    for (let row = 0; row < merge.rows; row++) {
      for (let column = 0; column < merge.columns; column++) {
        if (row || column) covered.add(anchor + row * width + column)
      }
    }
  }
  return (data.value?.rows ?? []).map((values, row) => {
    const cells = []
    for (let column = 0; column < width; column++) {
      const address = row * width + column
      if (covered.has(address)) continue
      const span = merges.get(address)
      const style = data.value?.cell_styles?.[row]?.[column]
      cells.push({
        column, text: values[column], span,
        style: style === undefined ? undefined : cellCSS(data.value?.styles?.[style]),
      })
    }
    return cells
  })
})

watch([sheet, attempt], async ([selected], _, onCleanup) => {
  const request = new AbortController()
  onCleanup(() => request.abort())
  loading.value = true
  error.value = ''
  try {
    const result = await api.documentPreview(props.path, selected, request.signal)
    if (!request.signal.aborted) data.value = result
  } catch (cause) {
    if (!request.signal.aborted) error.value = cause instanceof Error ? cause.message : 'Preview unavailable'
  } finally {
    if (!request.signal.aborted) loading.value = false
  }
}, { immediate: true })

function columnLabel(number: number): string {
  let label = ''
  for (let column = number; column > 0; column = Math.floor((column - 1) / 26)) {
    label = String.fromCharCode(65 + (column - 1) % 26) + label
  }
  return label
}

function cellCSS(style?: PreviewCellStyle): CSSProperties | undefined {
  if (!style) return
  return {
    color: style.color,
    backgroundColor: style.background,
    textAlign: style.align,
    fontWeight: style.bold ? 'bold' : undefined,
    fontStyle: style.italic ? 'italic' : undefined,
    textDecoration: style.underline ? 'underline' : undefined,
  }
}
</script>

<template>
  <section class="flex h-full min-h-0 w-full min-w-0 flex-col" :aria-label="kind === 'spreadsheet' ? 'Spreadsheet preview' : 'Document preview'" :aria-busy="loading">
    <div v-if="data?.sheets?.length" class="flex shrink-0 flex-wrap items-center gap-3 border-b border-zinc-800 px-4 py-2.5">
      <label class="flex min-w-0 items-center gap-3 text-sm">
        <span class="text-zinc-400">Worksheet</span>
        <select v-model.number="sheet" class="min-w-0 max-w-72 rounded border border-zinc-700 bg-zinc-900 px-2 py-1.5 text-zinc-100">
          <option v-for="(name, index) in data.sheets" :key="index" :value="index">{{ name }}</option>
        </select>
      </label>
      <div v-if="chartCount" role="group" aria-label="Worksheet view" class="flex items-center gap-1">
        <Button label="Cells" size="small" severity="secondary" :outlined="showingCharts" :aria-pressed="!showingCharts" :disabled="loading || !columns" @click="view = 'cells'" />
        <Button :label="`Charts (${chartCount})`" size="small" severity="secondary" :outlined="!showingCharts" :aria-pressed="showingCharts" :disabled="loading" @click="view = 'charts'" />
      </div>
    </div>
    <p v-if="loading" role="status" class="p-5 text-sm text-zinc-400">Loading preview…</p>
    <div v-else-if="error" class="space-y-3 p-5">
      <p role="alert" class="text-sm text-zinc-300">{{ error }}</p>
      <Button label="Retry preview" severity="secondary" outlined size="small" @click="attempt++" />
    </div>
    <template v-else-if="data">
      <p v-if="data.truncated" role="status" class="shrink-0 border-b border-zinc-800 px-4 py-2 text-xs text-zinc-400">Partial preview. Download the file to see all of its contents.</p>
      <p v-if="data.charts_partial" class="shrink-0 border-b border-zinc-800 px-4 py-2 text-xs text-zinc-400">Some charts or chart data could not be shown. Download the workbook for the complete charts.</p>
      <div v-if="showingCharts" class="min-h-0 flex-1 overflow-auto p-4">
        <section aria-label="Worksheet charts" class="grid gap-4 @container">
          <div class="grid items-start gap-4 @3xl:grid-cols-2">
            <WorksheetChart v-for="(chart, index) in data.charts" :key="`${sheet}-${index}`" :chart="chart" :index="index" />
          </div>
        </section>
      </div>
      <div v-else-if="kind === 'spreadsheet' && columns" class="min-h-0 flex-1 overflow-auto">
        <table class="min-w-full border-separate border-spacing-0 text-sm" aria-label="Spreadsheet data">
          <thead class="sticky top-0 z-10 bg-zinc-900 text-xs text-zinc-400">
            <tr>
              <th scope="col" class="border-b border-r border-zinc-800 px-2 py-2 text-right">#</th>
              <th v-for="column in columns" :key="column" scope="col" class="min-w-28 border-b border-r border-zinc-800 px-3 py-2 font-medium">{{ columnLabel(column) }}</th>
            </tr>
          </thead>
          <tbody>
            <tr v-for="(cells, row) in grid" :key="row" :class="workbook ? 'bg-white text-zinc-900' : 'odd:bg-zinc-900/45'">
              <th scope="row" class="sticky left-0 border-b border-r border-zinc-800 bg-zinc-900 px-2 py-1.5 text-right font-normal text-zinc-400">{{ row + 1 }}</th>
              <td v-for="cell in cells" :key="cell.column" :rowspan="cell.span?.rows" :colspan="cell.span?.columns" :style="cell.style" class="max-w-96 whitespace-pre-wrap break-words border-b border-r px-3 py-1.5 align-top" :class="workbook ? 'border-zinc-200' : 'border-zinc-800'">{{ cell.text }}</td>
            </tr>
          </tbody>
        </table>
      </div>
      <div v-else-if="kind === 'document' && data.blocks?.length" class="min-h-0 flex-1 overflow-auto px-4 py-6 sm:px-8">
        <article class="mx-auto max-w-3xl space-y-4 rounded-lg border border-zinc-800 bg-zinc-900 px-5 py-6 text-sm leading-relaxed sm:px-10 sm:py-8" aria-label="Document contents">
          <template v-for="(block, index) in data.blocks" :key="index">
            <div v-if="block.table" class="overflow-x-auto">
              <table class="w-full border-collapse">
                <tbody>
                  <tr v-for="(row, i) in block.table" :key="i">
                    <td v-for="(cell, j) in row" :key="j" class="whitespace-pre-wrap break-words border border-zinc-700 px-3 py-1.5 align-top">{{ cell }}</td>
                  </tr>
                </tbody>
              </table>
            </div>
            <component v-else :is="block.heading ? `h${Math.min(block.heading + 1, 6)}` : 'p'" class="min-h-4 whitespace-pre-wrap break-words" :class="block.heading ? (block.heading === 1 ? 'text-xl font-semibold' : 'text-base font-semibold') : undefined">{{ block.text }}</component>
          </template>
        </article>
      </div>
      <p v-else class="p-5 text-sm text-zinc-400">No contents to preview.</p>
    </template>
  </section>
</template>
