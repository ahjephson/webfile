<template>
  <div class="grid min-h-0 flex-1 grid-rows-[minmax(0,1fr)] gap-3 sm:grid-cols-2 lg:grid-cols-[minmax(0,3fr)_minmax(0,2fr)]">
    <slot />
  </div>
</template>

<style scoped>
:slotted(.tasks-pane) {
  min-width: 0;
  min-height: 0;
  overflow-y: auto;
  overscroll-behavior: contain;
  border: 1px solid var(--p-content-border-color);
  border-radius: var(--p-border-radius-lg);
}
</style>
