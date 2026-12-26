import { useEffect, useRef } from 'react'

// [F1224-646] A browser drops the focus of a button that is disabled while its request
// runs. When the request fails, put it back, unless the user has moved on meanwhile.
export function useRefocusOnFailure(failed: boolean) {
  const ref = useRef<HTMLButtonElement>(null)

  useEffect(() => {
    if (failed && document.activeElement === document.body) {
      ref.current?.focus({ preventScroll: true })
    }
  }, [failed])

  return ref
}
