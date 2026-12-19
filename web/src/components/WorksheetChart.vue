<script setup lang="ts">
import { onBeforeUnmount, onMounted, ref } from 'vue'
import {
  ArcElement, BarController, BarElement, CategoryScale, Chart, DoughnutController, Filler,
  Legend, LinearScale, LineController, LineElement, PieController, PointElement, Tooltip,
  type ChartConfiguration,
} from 'chart.js'
import type { WorkbookChart } from '@/types/files'

Chart.register(
  ArcElement, BarController, BarElement, CategoryScale, DoughnutController, Filler,
  Legend, LinearScale, LineController, LineElement, PieController, PointElement, Tooltip,
)

const props = defineProps<{ chart: WorkbookChart; index: number }>()
const canvas = ref<HTMLCanvasElement>()
const title = props.chart.title || `Chart ${props.index + 1}`
const series = props.chart.series
const labels = props.chart.labels
const palette = ['#126d69', '#3468a6', '#ad681c', '#7559a3', '#ad4962', '#538345', '#3e7b91', '#925d49']
const precision = props.chart.fraction_digits
const formatter = new Intl.NumberFormat(undefined, {
  style: props.chart.value_format === 'percent' ? 'percent' : 'decimal',
  minimumFractionDigits: precision?.minimum ?? 0,
  maximumFractionDigits: precision?.maximum ?? (props.chart.currency ? 15 : 3),
})
let instance: Chart | undefined

function formatValue(value: number): string {
  const { currency, currency_suffix: suffix, value_format: kind } = props.chart
  if (!currency || kind === 'percent') return formatter.format(value)
  const number = formatter.format(Math.abs(value))
  const sign = value < 0 ? '−' : ''
  return suffix ? `${sign}${number}\u00a0${currency}` : `${sign}${currency}${number}`
}

function color(index: number): string {
  return palette[index % palette.length]
}

function seriesName(index: number) {
  return series[index].name || `Series ${index + 1}`
}

onMounted(() => {
  if (!canvas.value) return
  const { kind, stacked } = props.chart
  const radial = kind === 'pie' || kind === 'doughnut'
  const horizontal = kind === 'horizontal-bar'
  const linear = kind === 'line' || kind === 'area'
  const valueAxis = { stacked, ticks: { callback: (value: string | number) => formatValue(Number(value)) } }
  const config: ChartConfiguration = {
    type: linear ? 'line' : radial ? kind : 'bar',
    data: {
      labels,
      datasets: series.map((entry, index) => {
        const accent = entry.color || color(index)
        return {
          data: entry.values,
          label: seriesName(index),
          backgroundColor: radial ? labels.map((_, label) => color(label)) : kind === 'area' ? accent + '55' : accent,
          borderColor: radial ? '#fff' : accent,
          borderWidth: linear ? 2 : radial ? 1 : 0,
          fill: kind === 'area',
          pointRadius: linear ? 3 : undefined,
        }
      }),
    },
    options: {
      responsive: true,
      maintainAspectRatio: false,
      animation: false,
      indexAxis: horizontal ? 'y' : 'x',
      scales: radial ? undefined : horizontal
        ? { x: valueAxis, y: { stacked } }
        : { x: { stacked }, y: valueAxis },
      plugins: {
        legend: { display: radial || series.length > 1, position: 'bottom' },
        tooltip: {
          callbacks: {
            label(item) {
              const value = item.raw
              return typeof value === 'number' ? `${item.dataset.label}: ${formatValue(value)}` : undefined
            },
          },
        },
      },
    },
  }
  instance = new Chart(canvas.value, config)
})

onBeforeUnmount(() => instance?.destroy())
</script>

<template>
  <article class="min-w-0 rounded-lg border border-zinc-300 bg-white p-4 text-zinc-900">
    <h3 class="mb-3 break-words text-base font-semibold">{{ title }}</h3>
    <div class="relative h-64 min-w-0 sm:h-72">
      <canvas ref="canvas" role="img" :aria-label="title" />
    </div>
    <details class="mt-3 text-xs">
      <summary class="cursor-pointer text-zinc-600">Chart data</summary>
      <div class="mt-2 overflow-auto">
        <table class="w-full text-left" :aria-label="`${title} data`">
          <thead>
            <tr>
              <th scope="col" class="border-b border-zinc-200 px-2 py-1">Category</th>
              <th v-for="(_, index) in series" :key="index" scope="col" class="border-b border-zinc-200 px-2 py-1 text-right">{{ seriesName(index) }}</th>
            </tr>
          </thead>
          <tbody>
            <tr v-for="(label, row) in labels" :key="row">
              <th scope="row" class="border-b border-zinc-200 px-2 py-1 font-normal">{{ label }}</th>
              <td v-for="(entry, index) in series" :key="index" class="border-b border-zinc-200 px-2 py-1 text-right tabular-nums">{{ entry.values[row] == null ? '—' : formatValue(entry.values[row]!) }}</td>
            </tr>
          </tbody>
        </table>
      </div>
    </details>
  </article>
</template>
