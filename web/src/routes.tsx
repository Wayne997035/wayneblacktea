import { Navigate, type RouteObject } from 'react-router-dom'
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
import { RouteErrorPage } from './pages/RouteErrorPage'
import { VisionPage } from './pages/VisionPage'
import { AutomationCandidatesPage } from './pages/AutomationCandidatesPage'
import { ChatView } from './presence/ChatView'
import { RunsPage } from './pages/RunsPage'

export const routes: RouteObject[] = [
  {
    path: '/',
    element: <PageShell />,
    // [F1224-334] Catches a crash of the shell itself.
    errorElement: <RouteErrorPage />,
    children: [
      {
        // [F1224-334] A page that throws is replaced inside the shell, so the menu stays.
        errorElement: <RouteErrorPage />,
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
          { path: 'runs', element: <RunsPage /> }, // [F1224-570]
          { path: 'automation/candidates', element: <AutomationCandidatesPage /> },
          { path: '*', element: <Navigate to="/" replace /> },
        ],
      },
    ],
  },
]
