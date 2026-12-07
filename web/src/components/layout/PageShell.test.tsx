import { describe, it, expect, vi } from 'vitest'
import { render, screen } from '@testing-library/react'
import { MemoryRouter, Routes, Route } from 'react-router-dom'

import { PageShell } from './PageShell'

vi.mock('./Sidebar', () => ({ Sidebar: () => null }))
vi.mock('./Header', () => ({ Header: () => null }))
vi.mock('../GlobalSearch/GlobalSearch', () => ({ GlobalSearch: () => null }))
vi.mock('../../hooks/useLLMHealth', () => ({
  useLLMHealth: () => ({
    isError: false,
    data: {
      status: 'degraded',
      providers: [{ provider: 'groq', model: 'no-such-model', sustained: true, last_reason: 'http_404' }],
    },
  }),
}))

describe('PageShell', () => {
  it('renders the LLM banner above the routed page', () => {
    // [F1203-59]
    render(
      <MemoryRouter initialEntries={['/x']}>
        <Routes>
          <Route element={<PageShell />}>
            <Route path="/x" element={<div data-testid="routed-page" />} />
          </Route>
        </Routes>
      </MemoryRouter>,
    )
    const banner = screen.getByRole('status')
    const page = screen.getByTestId('routed-page')
    expect(banner.compareDocumentPosition(page) & Node.DOCUMENT_POSITION_FOLLOWING).toBeTruthy()
  })
})
