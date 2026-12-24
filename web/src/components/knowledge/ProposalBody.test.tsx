// [F1224-336] Long proposal text can be expanded and read in full.
import { describe, it, expect } from 'vitest'
import { render, screen } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { ProposalBody } from './ProposalBody'

const paragraph = (text: string) => screen.getByText((_, el) => el?.tagName === 'P' && el.textContent === text)
const isClamped = (el: HTMLElement) => el.style.overflow === 'hidden' && el.style.display === '-webkit-box'

describe('ProposalBody', () => {
  // [F1224-336]
  it.each([
    ['37 characters on one line', '字'.repeat(37)],
    ['two short lines', 'first\nsecond'],
  ])('expands and collapses %s', async (_name, text) => {
    const user = userEvent.setup()
    render(<ProposalBody text={text} />)
    const body = paragraph(text)
    expect(body).toHaveClass('whitespace-pre-line', 'break-words')
    expect(isClamped(body)).toBe(true)
    expect(body.style.getPropertyValue('-webkit-line-clamp')).toBe('3')

    const button = screen.getByRole('button', { name: 'Show all' })
    expect(button).toHaveAttribute('aria-expanded', 'false')

    await user.click(button)
    expect(isClamped(body)).toBe(false)
    expect(body.style.getPropertyValue('-webkit-line-clamp')).toBe('')
    expect(button).toHaveTextContent('Show less')
    expect(button).toHaveAttribute('aria-expanded', 'true')

    await user.click(button)
    expect(isClamped(body)).toBe(true)
    expect(button).toHaveTextContent('Show all')
    expect(button).toHaveAttribute('aria-expanded', 'false')
  })

  // [F1224-336]
  it.each([
    ['36 characters', '字'.repeat(36)],
    ['36 characters outside the basic plane', '𠮷'.repeat(36)],
  ])('has no button for %s on one line', (_name, text) => {
    render(<ProposalBody text={text} />)
    expect(isClamped(paragraph(text))).toBe(true)
    expect(screen.queryByRole('button')).toBeNull()
  })

  // [F1224-336]
  it('renders nothing for empty text', () => {
    const { container } = render(<ProposalBody text="" />)
    expect(container).toBeEmptyDOMElement()
  })
})
