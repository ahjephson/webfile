import { inject, onBeforeUnmount, provide, reactive, type InjectionKey } from 'vue'
import type { ToastEvent, ToastMessageOptions } from 'primevue/toast'
import { useToast } from 'primevue/usetoast'

type TaskNotice = {
  taskId?: string
  severity: 'success' | 'warn' | 'error'
  summary: string
  detail?: string
  life: number
}

const taskNotificationsKey: InjectionKey<{
  add: (notice: TaskNotice) => void
  removeFailure: (taskId: string) => void
  dismiss: () => void
}> = Symbol('task-notifications')
const priority = { success: 0, warn: 1, error: 2 }
const sampleLimit = 3
const refreshDelay = 200

export function provideTaskNotifications() {
  const toast = useToast()
  let card: ToastMessageOptions | undefined
  const groups = new Map<string, TaskNotice & { count: number }>()
  const failures = new Map<string, string>()
  let total = 0
  let expiresAt = 0
  let refreshTimer: number | undefined
  let expiryTimer: number | undefined

  function reset() {
    window.clearTimeout(refreshTimer)
    window.clearTimeout(expiryTimer)
    refreshTimer = expiryTimer = undefined
    card = undefined
    groups.clear()
    failures.clear()
    total = expiresAt = 0
  }

  function dismiss() {
    const message = card
    reset()
    if (message) toast.remove(message)
  }

  function onClose({ message }: ToastEvent) {
    if (message === card) reset()
  }

  function refresh() {
    refreshTimer = undefined
    if (!total) { dismiss(); return }
    const examples = [...groups.values()].sort((a, b) => priority[b.severity] - priority[a.severity]).slice(0, sampleLimit)
    const first = examples[0]
    const summary = total === 1 ? first.summary : `${total} task notifications`
    let detail = first.detail
    if (total > 1) {
      const lines = examples.map(({ summary, detail, count }) => {
        const label = count > 1 ? `${count} × ${summary}` : summary
        return detail ? `${label}. ${detail}` : label
      })
      const remaining = total - examples.reduce((sum, example) => sum + example.count, 0)
      if (remaining) lines.push(`${remaining} more task ${remaining === 1 ? 'notification' : 'notifications'}`)
      detail = lines.join('\n')
    }
    const message = { severity: first.severity, summary, detail }
    if (card) {
      Object.assign(card, message)
    } else {
      // Keep the existing PrimeVue message mounted while the batch grows.
      card = reactive({ ...message, contentStyleClass: 'whitespace-pre-line break-words' })
      toast.add(card)
    }
  }

  function scheduleRefresh() {
    if (refreshTimer === undefined) refreshTimer = window.setTimeout(refresh, refreshDelay)
  }

  function add(notice: TaskNotice) {
    const key = JSON.stringify([notice.severity, notice.summary, notice.detail])
    if (notice.taskId && notice.severity === 'error') {
      removeFailure(notice.taskId)
      failures.set(notice.taskId, key)
    }
    total++
    const existing = groups.get(key)
    if (existing) {
      existing.count++
    } else {
      groups.set(key, { ...notice, count: 1 })
    }
    scheduleRefresh()

    const now = Date.now()
    expiresAt = Math.max(expiresAt, now + notice.life)
    window.clearTimeout(expiryTimer)
    expiryTimer = window.setTimeout(dismiss, expiresAt - now)
  }

  function removeFailure(taskId: string) {
    const key = failures.get(taskId)
    if (key === undefined) return
    failures.delete(taskId)
    const group = groups.get(key)!
    group.count--
    if (!group.count) groups.delete(key)
    total--
    scheduleRefresh()
  }

  provide(taskNotificationsKey, { add, removeFailure, dismiss })
  onBeforeUnmount(dismiss)
  return { onClose }
}

export function useTaskNotifications() {
  return inject(taskNotificationsKey)!
}
