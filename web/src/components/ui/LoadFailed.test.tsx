import { describe, it, expect, vi, afterEach } from 'vitest'
import { render, screen } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import i18next from 'i18next'
import { LoadFailed } from './LoadFailed'

afterEach(async () => {
  await i18next.changeLanguage('en')
})

describe('LoadFailed', () => {
  // [F1224-760][F1224-764]
  it.each([
    ['en', 'Failed to load', 'Retry'],
    ['zh-TW', '載入失敗', '重試'],
  ])('says it could not load and tries again', async (lang, message, retry) => {
    await i18next.changeLanguage(lang)
    const onRetry = vi.fn()
    const user = userEvent.setup()
    render(<LoadFailed onRetry={onRetry} />)

    expect(screen.getByRole('alert')).toHaveTextContent(message)
    const button = screen.getByRole('button', { name: retry })
    expect(button).toHaveClass('min-h-11')
    await user.click(button)
    expect(onRetry).toHaveBeenCalledTimes(1)
    // The handler takes no argument: a query's refetch must not be handed the click event.
    expect(onRetry).toHaveBeenCalledWith()
  })
})
