import { useEffect } from 'react'
import { X } from 'lucide-react'
import { useTranslation } from 'react-i18next'
import { useToastStore, type Toast } from '../../stores/toastStore'

interface ToastItemProps {
  toast: Toast;
}

// [F0925-25] [F1224-750] Text on a solid fill takes the page background colour.
const typeStyles: Record<Toast['type'], { bg: string; color: string }> = {
  error:   { bg: 'var(--color-error)',       color: 'var(--color-bg-base)' },
  success: { bg: 'var(--color-success)',     color: 'var(--color-bg-base)' },
  info:    { bg: 'var(--color-accent-blue)', color: 'var(--color-bg-base)' },
}

function ToastItem({ toast }: ToastItemProps) {
  const { t } = useTranslation()
  const { removeToast } = useToastStore()
  const duration = toast.duration ?? 5000

  useEffect(() => {
    const timer = setTimeout(() => removeToast(toast.id), duration)
    return () => clearTimeout(timer)
  }, [toast.id, duration, removeToast])

  const { bg, color } = typeStyles[toast.type]

  return (
    <div
      role="alert"
      aria-live="assertive"
      className="flex items-center gap-3 px-4 py-3 rounded-lg shadow-lg"
      style={{ background: bg, color, minWidth: '240px', maxWidth: '400px' }}
    >
      <span className="text-body flex-1">{toast.message}</span>
      <button
        type="button"
        onClick={() => removeToast(toast.id)}
        aria-label={t('common.dismiss')}
        className="shrink-0 opacity-80 hover:opacity-100"
        style={{ color, background: 'transparent', border: 'none', cursor: 'pointer', padding: 0 }}
      >
        <X size={16} />
      </button>
    </div>
  )
}

export function ToastContainer() {
  const { t } = useTranslation()
  const { toasts } = useToastStore()
  if (toasts.length === 0) return null

  return (
    <div
      className="fixed bottom-6 right-6 z-[100] flex flex-col gap-2"
      aria-label={t('common.notifications')}
    >
      {toasts.map((toast) => <ToastItem key={toast.id} toast={toast} />)}
    </div>
  )
}
