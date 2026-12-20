import { nextTick } from 'vue'

export function hasOpenModal() {
  return document.querySelector('[aria-modal="true"]') !== null
}

export function useOverlayFocus(isVisible: () => boolean) {
  let opener: HTMLElement | null = null

  function rememberOpener() {
    const active = document.activeElement
    opener = active instanceof HTMLElement && active !== document.body ? active : null
  }

  async function restoreFocus() {
    const target = opener
    await nextTick()
    if (isVisible() || target !== opener) return
    opener = null
    if (!target?.isConnected || target.matches(':disabled, [aria-disabled="true"]')) return
    const active = document.activeElement
    if (!active || active === document.body || active === document.documentElement || !active.isConnected) {
      target.focus({ preventScroll: true })
    }
  }

  return { rememberOpener, restoreFocus }
}
