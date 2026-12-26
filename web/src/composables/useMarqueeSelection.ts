import { onBeforeUnmount, onMounted, shallowRef, watch, type Ref } from 'vue'
import type { FileEntry } from '@/types/files'

export interface MarqueeLayout {
  content: HTMLElement
  columns: number
  rowHeight: number
  itemHeight: number
  gap: number
  leadingSpace?: number
}

type Point = { x: number; y: number }
type Rectangle = { left: number; top: number; width: number; height: number }
type Gesture = {
  id: number
  viewport: HTMLElement
  start: Point
  origin: Point
  pointer: Point
  entries: FileEntry[]
  previous: ReadonlySet<string>
  modifier: 'replace' | 'add' | 'toggle'
  listeners: AbortController
  lastRange: string
}

const dragThreshold = 4
const scrollEdge = 28

function scrollSpeed(position: number, start: number, end: number) {
  const edge = Math.min(scrollEdge, (end - start) / 3)
  const distance = position < start + edge ? position - start - edge : Math.max(0, position - end + edge)
  return Math.max(-22, Math.min(22, distance))
}

export function useMarqueeSelection(options: {
  host: Ref<HTMLElement | null>
  layout: () => MarqueeLayout | undefined
  entries: () => FileEntry[]
  selected: () => ReadonlySet<string>
  commit: (paths: Set<string>) => void
}) {
  const rectangle = shallowRef<Rectangle>()
  const preview = shallowRef<Set<string>>()
  let gesture: Gesture | undefined
  let frame = 0
  let lastFrame = 0
  let suppressClick = false

  function start(event: PointerEvent) {
    if (gesture) return
    suppressClick = false
    if (event.pointerType !== 'mouse' || !event.isPrimary || event.button !== 0 || !(event.target instanceof Element)) return
    if (event.target.closest('[data-file-entry], button, input, textarea, select, a, [contenteditable]')) return
    const viewport = event.target.closest<HTMLElement>('[data-file-viewport]')
    const layout = options.layout()
    const entries = options.entries()
    if (!viewport || !layout || !entries.length) return
    const bounds = viewport.getBoundingClientRect()
    if (event.clientX >= bounds.left + viewport.clientWidth || event.clientY >= bounds.top + viewport.clientHeight) return
    const content = layout.content.getBoundingClientRect()
    const point = { x: event.clientX, y: event.clientY }
    const listeners = new AbortController()
    gesture = {
      id: event.pointerId, viewport, start: point, pointer: point,
      origin: { x: point.x - content.left, y: point.y - content.top }, entries,
      previous: options.selected(), modifier: event.ctrlKey || event.metaKey ? 'toggle' : event.shiftKey ? 'add' : 'replace',
      listeners, lastRange: '',
    }
    const capture = { capture: true, signal: listeners.signal }
    window.addEventListener('pointermove', move, capture)
    window.addEventListener('pointerup', end, capture)
    window.addEventListener('pointercancel', cancelPointer, capture)
    window.addEventListener('lostpointercapture', cancelPointer, capture)
    window.addEventListener('keydown', escape, capture)
    window.addEventListener('blur', cancel, { signal: listeners.signal })
  }

  function move(event: PointerEvent) {
    const drag = gesture
    if (!drag || event.pointerId !== drag.id) return
    if (!(event.buttons & 1)) { cancel(); return }
    drag.pointer = { x: event.clientX, y: event.clientY }
    if (!preview.value) {
      if (Math.hypot(drag.pointer.x - drag.start.x, drag.pointer.y - drag.start.y) < dragThreshold) return
      const host = options.host.value
      if (!host) { cancel(); return }
      host.focus({ preventScroll: true })
      host.setPointerCapture(drag.id)
      suppressClick = true
      update()
      if (gesture) {
        lastFrame = performance.now()
        frame = requestAnimationFrame(animate)
      }
    }
    event.preventDefault()
  }

  function animate(now: number) {
    // Scale the scroll step by elapsed time so a slower display or browser
    // still scrolls steadily, and cap the step after a stall.
    const step = Math.min(64, Math.max(0, now - lastFrame)) * 60 / 1000
    lastFrame = now
    update(step)
    if (gesture) frame = requestAnimationFrame(animate)
  }

  function update(scroll = 0) {
    const drag = gesture
    const host = options.host.value
    const layout = options.layout()
    if (!drag || !host || !layout || !drag.viewport.isConnected) { cancel(); return }
    const { viewport, origin, pointer } = drag
    const bounds = viewport.getBoundingClientRect()
    const right = bounds.left + viewport.clientWidth
    const bottom = bounds.top + viewport.clientHeight
    if (scroll) viewport.scrollBy(scrollSpeed(pointer.x, bounds.left, right) * scroll, scrollSpeed(pointer.y, bounds.top, bottom) * scroll)
    const content = layout.content.getBoundingClientRect()
    const x = Math.max(bounds.left, Math.min(right, pointer.x))
    const y = Math.max(bounds.top, Math.min(bottom, pointer.y))
    const startX = Math.min(content.left + origin.x, x)
    const startY = Math.min(content.top + origin.y, y)
    const endX = Math.max(content.left + origin.x, x)
    const endY = Math.max(content.top + origin.y, y)
    const hostBounds = host.getBoundingClientRect()
    const left = Math.max(startX, bounds.left)
    const top = Math.max(startY, bounds.top)
    const width = Math.min(endX, right) - left
    const height = Math.min(endY, bottom) - top
    const old = rectangle.value
    if (!old || old.left !== left - hostBounds.left || old.top !== top - hostBounds.top || old.width !== width || old.height !== height) {
      rectangle.value = { left: left - hostBounds.left, top: top - hostBounds.top, width, height }
    }

    // Select by virtual row and column so scrolled-out entries stay selected.
    const leading = layout.leadingSpace ?? 0
    const columnStep = (content.width - leading + layout.gap) / layout.columns
    const firstColumn = Math.max(0, Math.floor((startX - content.left - leading + layout.gap) / columnStep))
    const lastColumn = Math.min(layout.columns - 1, Math.ceil((endX - content.left - leading) / columnStep) - 1)
    const firstRow = Math.max(0, Math.floor((startY - content.top - layout.itemHeight) / layout.rowHeight) + 1)
    const lastRow = Math.min(Math.ceil(drag.entries.length / layout.columns) - 1, Math.ceil((endY - content.top) / layout.rowHeight) - 1)
    const range = `${firstRow}:${lastRow}:${firstColumn}:${lastColumn}:${layout.columns}`
    if (range === drag.lastRange) return
    drag.lastRange = range
    const paths = new Set<string>(drag.modifier === 'replace' ? [] : drag.previous)
    for (let row = firstRow; row <= lastRow; row++) {
      for (let column = firstColumn; column <= lastColumn; column++) {
        const entry = drag.entries[row * layout.columns + column]
        if (!entry) break
        if (drag.modifier === 'toggle' && paths.has(entry.path)) paths.delete(entry.path)
        else paths.add(entry.path)
      }
    }
    preview.value = paths
  }

  function end(event: PointerEvent) {
    if (!gesture || event.pointerId !== gesture.id) return
    if (preview.value) {
      gesture.pointer = { x: event.clientX, y: event.clientY }
      update()
    }
    const paths = preview.value
    cancel()
    if (paths) options.commit(paths)
  }

  function cancelPointer(event: PointerEvent) {
    if (gesture?.id === event.pointerId) cancel()
  }

  function escape(event: KeyboardEvent) {
    if (event.key !== 'Escape' || !preview.value) return
    event.preventDefault()
    event.stopImmediatePropagation()
    cancel()
  }

  function cancel() {
    if (!gesture) return
    const { id, listeners } = gesture
    gesture = undefined
    listeners.abort()
    cancelAnimationFrame(frame)
    const host = options.host.value
    if (host?.hasPointerCapture(id)) host.releasePointerCapture(id)
    preview.value = undefined
    rectangle.value = undefined
  }

  function guardClick(event: MouseEvent) {
    if (!suppressClick || event.detail === 0) return
    suppressClick = false
    event.preventDefault()
    event.stopPropagation()
  }

  watch(options.entries, entries => {
    const displayed = gesture?.entries
    if (displayed && (displayed.length !== entries.length || displayed.some((entry, index) => entry.path !== entries[index].path))) cancel()
  })
  const hostListeners = new AbortController()
  onMounted(() => {
    // Keep Vue's event timestamps from interfering with drag starts and
    // ordinary clicks when the system clock moves backwards.
    const capture = { capture: true, signal: hostListeners.signal }
    options.host.value?.addEventListener('pointerdown', start, capture)
    options.host.value?.addEventListener('click', guardClick, capture)
  })
  onBeforeUnmount(() => {
    hostListeners.abort()
    cancel()
  })
  return { rectangle, preview, cancel }
}
