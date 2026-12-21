import { fireEvent, render, screen } from '@testing-library/react'
import { lazy, Suspense } from 'react'
import { afterEach, describe, expect, it, vi } from 'vitest'
import { ChunkErrorBoundary, isChunkLoadError } from './ChunkErrorBoundary'

describe('ChunkErrorBoundary', () => {
  afterEach(() => {
    vi.restoreAllMocks()
  })

  it('recognizes common dynamic import and chunk load errors', () => {
    expect(
      isChunkLoadError(
        new TypeError('Failed to fetch dynamically imported module: https://example.com/assets/SettingsModal.js'),
      ),
    ).toBe(true)
    expect(
      isChunkLoadError(new Error('Importing a module script failed.')),
    ).toBe(true)
    expect(
      isChunkLoadError(new Error('Loading chunk 42 failed.')),
    ).toBe(true)
    const named = new Error('Chunk missing')
    named.name = 'ChunkLoadError'
    expect(isChunkLoadError(named)).toBe(true)
    expect(isChunkLoadError(new Error('Unexpected render crash'))).toBe(false)
    expect(isChunkLoadError('not an error')).toBe(false)
  })

  it('renders children when there is no error', () => {
    render(
      <ChunkErrorBoundary onClose={vi.fn()} label="Settings">
        <div>Loaded content</div>
      </ChunkErrorBoundary>,
    )

    expect(screen.getByText('Loaded content')).toBeInTheDocument()
    expect(screen.queryByRole('alertdialog')).not.toBeInTheDocument()
  })

  it('shows a reload prompt when a lazy chunk import rejects and wires Reload and Close', async () => {
    const consoleError = vi.spyOn(console, 'error').mockImplementation(() => {})
    const onClose = vi.fn()
    const onReload = vi.fn()
    const BrokenLazy = lazy(() =>
      Promise.reject(
        new TypeError(
          'Failed to fetch dynamically imported module: /assets/SettingsModal-old.js',
        ),
      ),
    )

    render(
      <ChunkErrorBoundary
        label="Settings"
        onClose={onClose}
        onReload={onReload}
      >
        <Suspense fallback={<div>Loading...</div>}>
          <BrokenLazy />
        </Suspense>
      </ChunkErrorBoundary>,
    )

    const dialog = await screen.findByRole('alertdialog')
    expect(dialog).toHaveAccessibleName("Couldn't open Settings")
    expect(
      screen.getByText(/Edition may have been updated/i),
    ).toBeInTheDocument()

    const reloadButton = screen.getByRole('button', { name: 'Reload' })
    expect(reloadButton).toHaveFocus()

    fireEvent.click(reloadButton)
    expect(onReload).toHaveBeenCalledTimes(1)

    fireEvent.click(screen.getByRole('button', { name: 'Close' }))
    expect(onClose).toHaveBeenCalledTimes(1)

    consoleError.mockRestore()
  })

  it('closes the reload dialog on Escape and shows generic copy for non-chunk errors', async () => {
    const consoleError = vi.spyOn(console, 'error').mockImplementation(() => {})
    const onClose = vi.fn()
    const onReload = vi.fn()

    function ExplodingChild(): never {
      throw new Error('Unexpected failure')
    }

    render(
      <ChunkErrorBoundary
        label="Manage topics"
        onClose={onClose}
        onReload={onReload}
      >
        <ExplodingChild />
      </ChunkErrorBoundary>,
    )

    const dialog = await screen.findByRole('alertdialog')
    expect(dialog).toHaveAccessibleName("Couldn't open Manage topics")
    expect(
      screen.getByText(/Something went wrong while loading this view/i),
    ).toBeInTheDocument()

    fireEvent.keyDown(document, { key: 'Escape' })
    expect(onClose).toHaveBeenCalledTimes(1)

    consoleError.mockRestore()
  })

  it('calls window.location.reload when Reload is clicked and no onReload override is passed', async () => {
    const consoleError = vi.spyOn(console, 'error').mockImplementation(() => {})
    const reloadSpy = vi.fn()
    const originalLocation = window.location
    Object.defineProperty(window, 'location', {
      configurable: true,
      value: { ...originalLocation, reload: reloadSpy },
    })

    try {
      const BrokenLazy = lazy(() =>
        Promise.reject(
          new Error('Loading chunk SettingsModal failed.'),
        ),
      )

      render(
        <ChunkErrorBoundary label="Settings" onClose={vi.fn()}>
          <Suspense fallback={<div>Loading...</div>}>
            <BrokenLazy />
          </Suspense>
        </ChunkErrorBoundary>,
      )

      const reloadButton = await screen.findByRole('button', { name: 'Reload' })
      fireEvent.click(reloadButton)
      expect(reloadSpy).toHaveBeenCalledTimes(1)
    } finally {
      Object.defineProperty(window, 'location', {
        configurable: true,
        value: originalLocation,
      })
      consoleError.mockRestore()
    }
  })
})
