import { onBeforeUnmount, ref } from 'vue'

/** Copies text and reports success for two seconds. `copy` returns false without a clipboard. */
export function useCopy() {
  const copied = ref(false)
  let timer: ReturnType<typeof setTimeout> | undefined
  async function copy(text: string) {
    try {
      await navigator.clipboard.writeText(text)
    } catch {
      return false
    }
    copied.value = true
    clearTimeout(timer)
    timer = setTimeout(() => (copied.value = false), 2000)
    return true
  }
  onBeforeUnmount(() => clearTimeout(timer))
  return { copied, copy }
}
