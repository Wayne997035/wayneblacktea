import { useEffect, useRef } from 'react'
import { focusIfLost } from '../utils/focusIfLost'

// [F1224-783] For controls that are disabled while their request runs and may be gone
// after it. Call what this returns with the control that was pressed: once busy is over,
// a focus that was dropped goes back to it, or to the heading when it left the page.
export function useRefocusWhenDone(busy: boolean, headingId = ''): (pressed: HTMLElement) => void {
  const control = useRef<HTMLElement | null>(null)

  useEffect(() => {
    const pressed = control.current
    if (busy || !pressed) return
    control.current = null
    focusIfLost(() => (pressed.isConnected ? pressed : document.getElementById(headingId)))
  }, [busy, headingId])

  return (pressed) => {
    control.current = pressed
  }
}
