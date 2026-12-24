import { useCallback, useEffect } from 'react'
import { useTranslation } from 'react-i18next'
import { createBrowserRouter, RouterProvider, Navigate } from 'react-router-dom'
import { PageShell } from './components/layout/PageShell'
import { DashboardPage } from './pages/DashboardPage'
import { GtdPage } from './pages/GtdPage'
import { WorkspacePage } from './pages/WorkspacePage'
import { DecisionsPage } from './pages/DecisionsPage'
import { KnowledgePage } from './pages/KnowledgePage'
import { ReviewsPage } from './pages/ReviewsPage'
import { ProjectDetailPage } from './pages/ProjectDetailPage'
import { RepoDetailPage } from './pages/RepoDetailPage'
import { LearningHistoryPage } from './pages/LearningHistoryPage'
import { CalendarPage } from './pages/CalendarPage'
import { ProposalsPage } from './pages/ProposalsPage'
import { VisionPage } from './pages/VisionPage'
import { AutomationCandidatesPage } from './pages/AutomationCandidatesPage'
import { ChatView } from './presence/ChatView'
import { LoginPage } from './pages/LoginPage'
import { useAuthStore } from './stores/authStore'
import { ApiError, apiFetch } from './lib/api'

const router = createBrowserRouter([
  {
    path: '/',
    element: <PageShell />,
    children: [
      { index: true, element: <DashboardPage /> },
      { path: 'gtd', element: <GtdPage /> },
      { path: 'workspace', element: <WorkspacePage /> },
      { path: 'workspace/projects/:id', element: <ProjectDetailPage /> },
      { path: 'workspace/repos/:id', element: <RepoDetailPage /> },
      { path: 'decisions', element: <DecisionsPage /> },
      { path: 'knowledge', element: <KnowledgePage /> },
      { path: 'reviews', element: <ReviewsPage /> },
      { path: 'learning/history', element: <LearningHistoryPage /> },
      { path: 'calendar', element: <CalendarPage /> },
      { path: 'proposals', element: <ProposalsPage /> },
      { path: 'vision', element: <VisionPage /> },
      { path: 'presence', element: <ChatView /> }, // [F1209-36]
      { path: 'automation/candidates', element: <AutomationCandidatesPage /> },
      { path: '*', element: <Navigate to="/" replace /> },
    ],
  },
])

export function App() {
  const status = useAuthStore((s) => s.status)
  const setStatus = useAuthStore((s) => s.setStatus)

  const { t } = useTranslation()

  // [F1224-281] Only a 401 means "signed out". Any other failure, including no
  // HTTP response at all, means we could not ask.
  const probe = useCallback(() => {
    apiFetch('/api/context/today')
      .then(() => setStatus('authenticated'))
      .catch((err: unknown) =>
        setStatus(err instanceof ApiError && err.status === 401 ? 'unauthenticated' : 'unreachable'),
      )
  }, [setStatus])

  useEffect(() => {
    probe()
  }, [probe])

  const retry = () => {
    setStatus('loading')
    probe()
  }

  if (status === 'loading') {
    return (
      <div
        className="flex items-center justify-center min-h-screen"
        style={{ background: 'var(--color-bg-base)', color: 'var(--color-text-muted)' }}
      >
        <span className="text-sm">{t('common.loading')}</span>
      </div>
    )
  }

  if (status === 'unauthenticated') {
    return <LoginPage />
  }

  if (status === 'unreachable') {
    return (
      <div
        className="flex flex-col items-center justify-center gap-4 min-h-screen px-4 text-center"
        style={{ background: 'var(--color-bg-base)', color: 'var(--color-text-primary)' }}
      >
        <p role="alert" className="text-sm">
          {t('auth.unreachable')}
        </p>
        <button
          type="button"
          onClick={retry}
          className="rounded-lg px-6 min-h-11 text-sm font-medium"
          style={{ background: 'var(--color-accent-blue)', color: 'var(--color-bg-base)' }}
        >
          {t('common.retry')}
        </button>
      </div>
    )
  }

  return <RouterProvider router={router} />
}
