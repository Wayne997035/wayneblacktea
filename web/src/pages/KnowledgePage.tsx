import { useState, useEffect, useRef } from 'react'
import { useTranslation } from 'react-i18next'
import { Search, Plus, X } from 'lucide-react'
import { useKnowledge, useKnowledgeSearch, useCreateKnowledge } from '../hooks/useKnowledge'
import { useRefocusOnFailure } from '../hooks/useRefocusOnFailure'
import { focusIfLost } from '../utils/focusIfLost'
import { KnowledgeCard } from '../components/knowledge/KnowledgeCard'
import { PendingProposalsSection } from '../components/knowledge/PendingProposalsSection'
import { LoadingSkeleton } from '../components/ui/LoadingSkeleton'
import { EmptyState } from '../components/ui/EmptyState'
import type { KnowledgeType, CreateKnowledgeRequest } from '../types/api'

const KNOWLEDGE_TYPES: KnowledgeType[] = ['article', 'til', 'bookmark', 'zettelkasten']
const TYPE_KEYS: Record<KnowledgeType, string> = {
  article: 'knowledge.types.article',
  til: 'knowledge.types.til',
  bookmark: 'knowledge.types.bookmark',
  zettelkasten: 'knowledge.types.note',
}

function useDebounce<T>(value: T, delay: number): T {
  const [debounced, setDebounced] = useState(value)
  useEffect(() => {
    const timer = setTimeout(() => setDebounced(value), delay)
    return () => clearTimeout(timer)
  }, [value, delay])
  return debounced
}

const INPUT_STYLE: React.CSSProperties = {
  background: 'var(--color-bg-input)',
  border: '1px solid var(--color-border)',
  color: 'var(--color-text-primary)',
  outline: 'none',
}

interface AddFormState {
  type: KnowledgeType;
  title: string;
  content: string;
  url: string;
}

const EMPTY_FORM: AddFormState = { type: 'article', title: '', content: '', url: '' }

export function KnowledgePage() {
  const { t } = useTranslation()
  const [searchInput, setSearchInput] = useState('')
  const [showForm, setShowForm] = useState(false)
  const [form, setForm] = useState<AddFormState>(EMPTY_FORM)
  const firstFieldRef = useRef<HTMLSelectElement>(null)
  const addButtonRef = useRef<HTMLButtonElement>(null)
  const openerRef = useRef<Element | null>(null)

  const debouncedSearch = useDebounce(searchInput, 350)
  const isSearching = debouncedSearch.trim().length > 0

  const { data: listData, isLoading: listLoading, isError: listError } = useKnowledge()
  const { data: searchData, isLoading: searchLoading, isError: searchError } = useKnowledgeSearch(debouncedSearch)
  const createMutation = useCreateKnowledge()
  const submitRef = useRefocusOnFailure(createMutation.isError) // [F1224-704]

  const items = isSearching ? (searchData ?? []) : (listData ?? [])
  const isLoading = isSearching ? searchLoading : listLoading
  const isError = isSearching ? searchError : listError

  function openForm() {
    openerRef.current = document.activeElement
    setForm(EMPTY_FORM)
    setShowForm(true)
    setTimeout(() => firstFieldRef.current?.focus(), 50)
  }

  function closeForm() {
    setShowForm(false)
    setForm(EMPTY_FORM)
  }

  // [F1224-754] Cancel goes back to whatever opened the form.
  function cancelForm() {
    closeForm()
    const opener = openerRef.current
    focusIfLost(() =>
      opener instanceof HTMLElement && opener !== document.body && opener.isConnected
        ? opener
        : addButtonRef.current,
    )
  }

  function handleSubmit(e: React.FormEvent) {
    e.preventDefault()
    if (!form.title.trim() || !form.content.trim()) return

    const body: CreateKnowledgeRequest = {
      type: form.type,
      title: form.title.trim(),
      content: form.content.trim(),
      url: form.url.trim() || null,
    }

    createMutation.mutate(body, {
      onSuccess: () => {
        closeForm()
        // The header button: the empty state's one goes away with the first entry.
        focusIfLost(() => addButtonRef.current) // [F1224-754]
      },
    })
  }

  return (
    <div className="p-6 max-w-[1200px] mx-auto">
      <div className="flex items-center justify-between mb-4">
        <h1 id="knowledge-heading" tabIndex={-1} className="text-page-title" style={{ color: 'var(--color-text-primary)' }}>
          {t('knowledge.title')}
        </h1>
        <button
          ref={addButtonRef}
          type="button"
          onClick={openForm}
          className="flex items-center gap-2 rounded-md px-3 py-2 text-body-sm transition-colors min-h-11 sm:min-h-0"
          style={{
            background: 'var(--color-accent-fill)',
            color: 'var(--color-bg-base)',
            border: 'none',
            cursor: 'pointer',
          }}
          aria-label={t('knowledge.addEntry')}
        >
          <Plus size={14} aria-hidden="true" />
          {t('knowledge.addEntry')}
        </button>
      </div>

      {/* Search bar */}
      <div className="relative mb-6" style={{ maxWidth: '320px' }}>
        <Search
          size={14}
          aria-hidden="true"
          className="absolute left-3 top-1/2 -translate-y-1/2"
          style={{ color: 'var(--color-text-muted)' }}
        />
        <input
          type="text"
          value={searchInput}
          onChange={(e) => setSearchInput(e.target.value)}
          placeholder={t('knowledge.searchPlaceholder')}
          className="w-full rounded-md pl-9 pr-3 py-2 h-9 text-body min-h-11 sm:min-h-0"
          style={INPUT_STYLE}
          onFocus={(e) => { e.currentTarget.style.borderColor = 'var(--color-border-focus)' }}
          onBlur={(e) => { e.currentTarget.style.borderColor = 'var(--color-border)' }}
          aria-label={t('knowledge.searchPlaceholder')}
        />
      </div>

      {/* Add form */}
      {showForm && (
        <div
          className="rounded-lg p-5 mb-6"
          style={{
            background: 'var(--color-bg-card)',
            border: '1px solid var(--color-border)',
          }}
        >
          <div className="flex items-center justify-between mb-4">
            <h2 className="text-card-title" style={{ color: 'var(--color-text-primary)' }}>
              {t('knowledge.addEntry')}
            </h2>
            <button
              type="button"
              onClick={cancelForm}
              className="inline-flex items-center justify-center rounded p-1 transition-colors min-h-11 sm:min-h-0 min-w-11 sm:min-w-0"
              style={{ background: 'transparent', border: 'none', cursor: 'pointer', color: 'var(--color-text-muted)' }}
              aria-label={t('common.cancel')}
            >
              <X size={16} aria-hidden="true" />
            </button>
          </div>

          <form onSubmit={handleSubmit} noValidate>
            <div className="grid gap-4">
              {/* Type selector */}
              <div>
                <label
                  htmlFor="knowledge-type"
                  className="text-label block mb-1"
                  style={{ color: 'var(--color-text-muted)' }}
                >
                  {t('knowledge.form.type')}
                </label>
                <select
                  id="knowledge-type"
                  ref={firstFieldRef}
                  value={form.type}
                  onChange={(e) => setForm((f) => ({ ...f, type: e.target.value as KnowledgeType }))}
                  className="rounded-md px-3 py-2 text-body h-9 w-full min-h-11 sm:min-h-0"
                  style={INPUT_STYLE}
                >
                  {KNOWLEDGE_TYPES.map((type) => (
                    <option key={type} value={type}>{t(TYPE_KEYS[type])}</option>
                  ))}
                </select>
              </div>

              {/* Title */}
              <div>
                <label
                  htmlFor="knowledge-title"
                  className="text-label block mb-1"
                  style={{ color: 'var(--color-text-muted)' }}
                >
                  {t('knowledge.form.title')}
                </label>
                <input
                  id="knowledge-title"
                  type="text"
                  value={form.title}
                  onChange={(e) => setForm((f) => ({ ...f, title: e.target.value }))}
                  placeholder={t('knowledge.form.titlePlaceholder')}
                  className="rounded-md px-3 py-2 h-9 text-body w-full min-h-11 sm:min-h-0"
                  style={INPUT_STYLE}
                  onFocus={(e) => { e.currentTarget.style.borderColor = 'var(--color-border-focus)' }}
                  onBlur={(e) => { e.currentTarget.style.borderColor = 'var(--color-border)' }}
                  required
                />
              </div>

              {/* Content */}
              <div>
                <label
                  htmlFor="knowledge-content"
                  className="text-label block mb-1"
                  style={{ color: 'var(--color-text-muted)' }}
                >
                  {t('knowledge.form.content')}
                </label>
                <textarea
                  id="knowledge-content"
                  value={form.content}
                  onChange={(e) => setForm((f) => ({ ...f, content: e.target.value }))}
                  placeholder={t('knowledge.form.contentPlaceholder')}
                  rows={4}
                  className="rounded-md px-3 py-2 text-body w-full resize-y"
                  style={{ ...INPUT_STYLE, minHeight: '96px' }}
                  onFocus={(e) => { e.currentTarget.style.borderColor = 'var(--color-border-focus)' }}
                  onBlur={(e) => { e.currentTarget.style.borderColor = 'var(--color-border)' }}
                  required
                />
              </div>

              {/* URL (optional) */}
              <div>
                <label
                  htmlFor="knowledge-url"
                  className="text-label block mb-1"
                  style={{ color: 'var(--color-text-muted)' }}
                >
                  {t('knowledge.form.url')}
                </label>
                <input
                  id="knowledge-url"
                  type="url"
                  value={form.url}
                  onChange={(e) => setForm((f) => ({ ...f, url: e.target.value }))}
                  placeholder={t('knowledge.form.urlPlaceholder')}
                  className="rounded-md px-3 py-2 h-9 text-body w-full min-h-11 sm:min-h-0"
                  style={INPUT_STYLE}
                  onFocus={(e) => { e.currentTarget.style.borderColor = 'var(--color-border-focus)' }}
                  onBlur={(e) => { e.currentTarget.style.borderColor = 'var(--color-border)' }}
                />
              </div>
            </div>

            {/* Form error */}
            {createMutation.isError && (
              <p
                className="text-body-sm mt-3"
                style={{ color: 'var(--color-error)' }}
                role="alert"
              >
                {/* [F1224-752] */}
                {t('common.errors.saveFailed')}
              </p>
            )}

            {/* Actions */}
            <div className="flex justify-end gap-3 mt-5">
              <button
                type="button"
                onClick={cancelForm}
                className="rounded-md px-4 py-2 text-body-sm transition-colors min-h-11 sm:min-h-0"
                style={{
                  background: 'transparent',
                  border: '1px solid var(--color-border)',
                  color: 'var(--color-text-muted)',
                  cursor: 'pointer',
                }}
              >
                {t('common.cancel')}
              </button>
              <button
                ref={submitRef}
                type="submit"
                disabled={createMutation.isPending || !form.title.trim() || !form.content.trim()}
                className="rounded-md px-4 py-2 text-body-sm transition-opacity min-h-11 sm:min-h-0"
                style={{
                  background: 'var(--color-accent-fill)',
                  color: 'var(--color-bg-base)',
                  border: 'none',
                  cursor: createMutation.isPending ? 'not-allowed' : 'pointer',
                  opacity: createMutation.isPending ? 0.6 : 1,
                }}
              >
                {createMutation.isPending ? t('common.loading') : t('common.add')}
              </button>
            </div>
          </form>
        </div>
      )}

      {/* Pending Concept Proposals */}
      <PendingProposalsSection />

      {/* Error banner */}
      {isError && (
        <div
          className="rounded-md p-3 mb-6 text-body-sm"
          style={{
            background: 'var(--color-error-bg)', // [F0925-25]
            border: '1px solid var(--color-error)',
            color: 'var(--color-error)',
          }}
          role="alert"
        >
          {t('error.loadFailed')}
        </div>
      )}

      {/* List */}
      {isLoading ? (
        <div className="grid gap-3">
          {Array.from({ length: 4 }, (_, i) => (
            <LoadingSkeleton key={i} className="h-28 w-full" />
          ))}
        </div>
      ) : items.length === 0 ? (
        // [F1224-753] A failed read with nothing on hand is not an empty list.
        isError ? null : <EmptyState
          messageKey="knowledge.noItems"
          ctaLabelKey="knowledge.addEntry"
          onCta={openForm}
        />
      ) : (
        <div className="grid gap-3">
          {items.map((item) => (
            <KnowledgeCard key={item.id} item={item} />
          ))}
        </div>
      )}
    </div>
  )
}
