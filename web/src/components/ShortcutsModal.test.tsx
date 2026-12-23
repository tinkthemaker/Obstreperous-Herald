import { fireEvent, render, screen } from '@testing-library/react'
import { describe, expect, it, vi } from 'vitest'
import { ShortcutsModal } from './ShortcutsModal'

describe('ShortcutsModal', () => {
  it('renders nothing when closed', () => {
    const onClose = vi.fn<() => void>()
    render(<ShortcutsModal open={false} onClose={onClose} />)

    expect(screen.queryByRole('dialog')).toBeNull()
  })

  it('renders every Edition keyboard binding in a dialog', () => {
    const onClose = vi.fn<() => void>()
    render(<ShortcutsModal open onClose={onClose} />)

    const dialog = screen.getByRole('dialog', { name: 'Keyboard shortcuts' })
    expect(dialog).toHaveAttribute('aria-modal', 'true')

    const keys = Array.from(dialog.querySelectorAll('kbd')).map((kbd) => kbd.textContent)
    expect(keys).toEqual(
      expect.arrayContaining([
        'j',
        'k',
        'n',
        'p',
        'Shift+J',
        'Shift+K',
        '→',
        '←',
        'o',
        'Enter',
        'm',
        's',
        '+',
        '=',
        '-',
        'v',
        'c',
        'r',
        'Shift+A',
        'g h',
        'g a',
        'g s',
        'g t',
        '/',
        '?',
        'Esc',
      ]),
    )

    expect(dialog).toHaveTextContent('Smart-page down')
    expect(dialog).toHaveTextContent('Jump to the next story')
    expect(dialog).toHaveTextContent('Open the focused sub-article or essay')
    expect(dialog).toHaveTextContent('Less like this (mute to a 1-line strip, stays unread)')
  })

  it('calls onClose from the close button', () => {
    const onClose = vi.fn<() => void>()
    render(<ShortcutsModal open onClose={onClose} />)

    fireEvent.click(screen.getByRole('button', { name: 'Close keyboard shortcuts' }))

    expect(onClose).toHaveBeenCalledTimes(1)
  })
})
