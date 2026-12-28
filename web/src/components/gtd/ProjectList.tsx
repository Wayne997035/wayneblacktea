import { useState } from 'react'
import { useNavigate } from 'react-router-dom'
import { useTranslation } from 'react-i18next'
import { ProjectCard } from '../dashboard/ProjectCard'
import { EmptyState } from '../ui/EmptyState'
import type { Project, ProjectStatus } from '../../types/api'

interface ProjectListProps {
  projects: Project[];
  onEdit?: (project: Project) => void;
}

type TabFilter = 'all' | ProjectStatus

const tabs: { key: TabFilter; labelKey: string }[] = [
  { key: 'all',       labelKey: 'gtd.tabs.all' },
  { key: 'active',    labelKey: 'gtd.tabs.active' },
  { key: 'on_hold',   labelKey: 'gtd.tabs.on_hold' },
  { key: 'completed', labelKey: 'gtd.tabs.completed' },
]

export function ProjectList({ projects, onEdit }: ProjectListProps) {
  const { t } = useTranslation()
  const navigate = useNavigate()
  const [activeTab, setActiveTab] = useState<TabFilter>('all')

  const filtered = activeTab === 'all'
    ? projects
    : projects.filter((p) => p.status === activeTab)

  return (
    <div>
      {/* Tab bar */}
      <div
        role="tablist"
        aria-label={t('gtd.projectsTablistLabel')}
        className="flex gap-1 mb-4 border-b"
        style={{ borderColor: 'var(--color-border)' }}
      >
        {tabs.map(({ key, labelKey }) => {
          const selected = activeTab === key // [F0929-52]
          return (
            <button
              key={key}
              id={`gtd-project-tab-${key}`}
              type="button"
              role="tab"
              aria-selected={selected}
              aria-controls="gtd-project-tabpanel"
              onClick={() => setActiveTab(key)}
              className="min-h-11 sm:min-h-0 px-4 py-2 text-body transition-colors"
              style={{
                color: selected ? 'var(--color-text-primary)' : 'var(--color-text-muted)',
                borderBottom: selected ? '2px solid var(--color-accent-blue)' : '2px solid transparent',
                background: 'transparent',
                marginBottom: '-1px',
              }}
            >
              {t(labelKey)}
            </button>
          )
        })}
      </div>

      <div
        id="gtd-project-tabpanel"
        role="tabpanel"
        aria-labelledby={`gtd-project-tab-${activeTab}`}
      >
        {filtered.length === 0 ? (
          <EmptyState messageKey="gtd.noProjects" />
        ) : (
          <div className="flex flex-col gap-3">
            {filtered.map((project) => (
              <ProjectCard
                key={project.id}
                project={project}
                variant="expanded"
                onClick={() => navigate(`/workspace/projects/${project.id}`)}
                onEdit={onEdit}
              />
            ))}
          </div>
        )}
      </div>
    </div>
  )
}
