import { useState, useRef } from 'react'
import { GitBranch, ChevronRight } from 'lucide-react'
import { useTranslation } from 'react-i18next'
import { useNavigate } from 'react-router-dom'
import type { Repo } from '../../types/api'

interface RepoCardProps {
  repo: Repo;
}

// [F0925-25]
const languageColors: Record<string, { bg: string; color: string }> = {
  Go:         { bg: 'var(--color-lang-go)',         color: 'var(--color-white)' },
  TypeScript: { bg: 'var(--color-lang-typescript)', color: 'var(--color-white)' },
  Java:       { bg: 'var(--color-lang-java)',        color: 'var(--color-white)' },
}

function LanguageBadge({ language }: { language: string | null | undefined }) {
  if (!language) return null
  const style = languageColors[language] ?? { bg: 'var(--color-bg-hover)', color: 'var(--color-text-muted)' }
  return (
    <span
      className="text-label px-2 py-0.5 rounded-full"
      style={{ background: style.bg, color: style.color }}
    >
      {language}
    </span>
  )
}

export function RepoCard({ repo }: RepoCardProps) {
  const { t } = useTranslation()
  const navigate = useNavigate()
  const [isOpen, setIsOpen] = useState(false)
  const issuesRef = useRef<HTMLUListElement>(null)
  const issues = repo.known_issues ?? []
  const hasIssues = issues.length > 0

  const issuesId = `issues-${repo.id}`

  const goToDetail = () => {
    navigate(`/workspace/repos/${repo.id}`)
  }

  // The card is keyboard-activatable: Enter / Space triggers navigation.
  const handleKeyDown = (e: React.KeyboardEvent<HTMLElement>) => {
    if (e.target !== e.currentTarget) return // [F1224-761] a key on a button inside is that button's
    if (e.key === 'Enter' || e.key === ' ') {
      e.preventDefault()
      goToDetail()
    }
  }

  // Click handler must ignore clicks bubbled up from the issues toggle so
  // expanding known issues does not unexpectedly navigate away.
  const handleCardClick = (e: React.MouseEvent<HTMLElement>) => {
    const target = e.target as HTMLElement
    if (target.closest('[data-no-card-nav]')) return
    goToDetail()
  }

  return (
    <article
      role="link"
      tabIndex={0}
      aria-label={t('workspace.openRepo', { name: repo.name })}
      onClick={handleCardClick}
      onKeyDown={handleKeyDown}
      className="rounded-lg p-4 transition-colors cursor-pointer focus:outline-none focus:ring-2"
      style={{
        background: 'var(--color-bg-card)',
        border: '1px solid var(--color-border)',
        minHeight: '112px',
      }}
      onMouseEnter={(e) => { e.currentTarget.style.background = 'var(--color-bg-hover)' }}
      onMouseLeave={(e) => { e.currentTarget.style.background = 'var(--color-bg-card)' }}
    >
      <div className="flex items-start gap-2 mb-1">
        <LanguageBadge language={repo.language} />
        <span className="font-mono text-card-title flex-1 truncate" style={{ color: 'var(--color-text-primary)' }}>
          {repo.name}
        </span>
        {/* Status dot */}
        <span
          className="w-2 h-2 rounded-full shrink-0 mt-1.5"
          style={{ background: repo.status === 'active' ? 'var(--color-success)' : 'var(--color-text-muted)' }}
          aria-label={t('common.statusValue', { status: repo.status })}
        />
      </div>

      {repo.description && (
        <p className="text-body-sm truncate mb-1" style={{ color: 'var(--color-text-muted)' }}>
          {repo.description}
        </p>
      )}

      {repo.current_branch && (
        <div className="flex items-center gap-1 mb-1">
          <GitBranch size={12} aria-hidden="true" style={{ color: 'var(--color-text-muted)' }} />
          <span className="font-mono text-caption" style={{ color: 'var(--color-text-muted)' }}>
            {repo.current_branch}
          </span>
        </div>
      )}

      {repo.next_planned_step && (
        <p className="text-body-sm truncate mb-2" style={{ color: 'var(--color-text-muted)' }}>
          {repo.next_planned_step}
        </p>
      )}

      {hasIssues && (
        <div data-no-card-nav>
          <button
            type="button"
            onClick={(e) => {
              e.stopPropagation()
              setIsOpen((v) => !v)
            }}
            aria-expanded={isOpen}
            aria-controls={issuesId}
            className="flex items-center gap-1 text-caption transition-colors"
            style={{ color: 'var(--color-warning)', background: 'transparent', border: 'none', cursor: 'pointer', padding: 0 }}
          >
            <ChevronRight
              size={12}
              aria-hidden="true"
              style={{ transition: 'transform 200ms', transform: isOpen ? 'rotate(90deg)' : 'rotate(0deg)' }}
            />
            {t('workspace.issues', { count: issues.length })}
          </button>

          <ul
            id={issuesId}
            ref={issuesRef}
            aria-label={t('workspace.knownIssues')}
            style={{
              overflow: 'hidden',
              maxHeight: isOpen ? `${(issuesRef.current?.scrollHeight ?? 200)}px` : '0',
              transition: 'max-height 250ms ease',
              marginTop: isOpen ? '8px' : '0',
            }}
          >
            {issues.map((issue, idx) => (
              <li key={idx} className="text-body-sm flex gap-2 py-0.5" style={{ color: 'var(--color-warning)' }}>
                <span aria-hidden="true">•</span>
                <span>{issue}</span>
              </li>
            ))}
          </ul>
        </div>
      )}
    </article>
  )
}
