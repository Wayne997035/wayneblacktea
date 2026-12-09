import { describe, expect, it } from 'vitest'
import { render, screen } from '@testing-library/react'
import { MemoryRouter } from 'react-router-dom'
import { Sidebar } from './Sidebar'
import en from '../../i18n/en.json'

describe('Sidebar', () => {
  // [F1209-36]
  it('Sidebar renders a link to /presence', () => {
    render(
      <MemoryRouter>
        <Sidebar />
      </MemoryRouter>,
    )
    const link = screen.getByRole('link', { name: en.nav.presence })
    expect(link).toHaveAttribute('href', '/presence')
  })
})
