import { inject, onBeforeUnmount, provide, reactive, type InjectionKey } from 'vue'
import type { ToastEvent, ToastMessageOptions } from 'primevue/toast'
import { useToast } from 'primevue/usetoast'

type TaskNotice = {
  severity: 'success' | 'warn' | 'error'
  summary: string
  detail?: string
  life: number
}

const taskNotificationsKey: InjectionKey<{
  add: (notice: TaskNotice) => void
  dismiss: () => void
}> = Symbol('task-notifications')
const priority = { success: 0, warn: 1, error: 2 }
const sampleLimit = 3
const refreshDelay = 200

export function provideTaskNotifications() {
  const toast = useToast()
  let card: ToastMessageOptions | undefined
  let examples: (TaskNotice & { count: number })[] = []
  let total = 0
  let expiresAt = 0
  let refreshTimer: number | undefined
  let expiryTimer: number | undefined

  function reset() {
    window.clearTimeout(refreshTimer)
    window.clearTimeout(expiryTimer)
    refreshTimer = expiryTimer = undefined
    card = undefined
    examples = []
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

  function add(notice: TaskNotice) {
    total++
    const existing = examples.find(example =>
      example.severity === notice.severity && example.summary === notice.summary && example.detail === notice.detail)
    if (existing) {
      existing.count++
    } else {
      examples.push({ ...notice, count: 1 })
      examples.sort((a, b) => priority[b.severity] - priority[a.severity])
      if (examples.length > sampleLimit) examples.pop()
    }
    if (refreshTimer === undefined) refreshTimer = window.setTimeout(refresh, refreshDelay)

    const now = Date.now()
    expiresAt = Math.max(expiresAt, now + notice.life)
    window.clearTimeout(expiryTimer)
    expiryTimer = window.setTimeout(dismiss, expiresAt - now)
  }

  provide(taskNotificationsKey, { add, dismiss })
  onBeforeUnmount(dismiss)
  return { onClose }
}

export function useTaskNotifications() {
  const { add, dismiss } = inject(taskNotificationsKey)!
  onBeforeUnmount(dismiss)
  return add
}
