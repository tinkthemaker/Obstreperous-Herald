import { fireEvent, render, screen, within } from '@testing-library/react'
import { describe, expect, it, vi } from 'vitest'
import type { AISettings } from '../api/types'
import { AiSettingsPane } from './AiSettingsPane'

const settings: AISettings = { check_single_source: true, comparison_text_limit: 32000 }

describe('AiSettingsPane', () => {
  it('loads and saves each setting on its own', async () => {
    const onSave = vi.fn(async (patch: Partial<AISettings>) => ({ ...settings, ...patch }))
    render(<AiSettingsPane isOffline={false} onLoad={vi.fn(async () => settings)} onSave={onSave} />)
    const check = await screen.findByRole('group', { name: /only one reports/ })
    expect(within(check).getByRole('button', { name: 'On' })).toHaveAttribute('aria-pressed', 'true')
    fireEvent.click(within(check).getByRole('button', { name: 'Off' }))
    expect(onSave).toHaveBeenLastCalledWith({ check_single_source: false })
    expect(await screen.findByText('Saved')).toBeInTheDocument()
    expect(within(check).getByRole('button', { name: 'Off' })).toHaveAttribute('aria-pressed', 'true')

    const limit = screen.getByRole('group', { name: 'Comparison text limit' })
    fireEvent.click(within(limit).getByRole('button', { name: '16,000' }))
    expect(onSave).toHaveBeenLastCalledWith({ comparison_text_limit: 16000 })
  })

  it('shows a stored limit that is not one of the choices', async () => {
    render(
      <AiSettingsPane isOffline={false} onLoad={vi.fn(async () => ({ ...settings, comparison_text_limit: 9000 }))} onSave={vi.fn()} />,
    )
    expect(await screen.findByRole('button', { name: '9,000' })).toHaveAttribute('aria-pressed', 'true')
  })

  it('reports failures and retries loading', async () => {
    const onLoad = vi.fn().mockRejectedValueOnce(new Error('server is down')).mockResolvedValue(settings)
    const onSave = vi.fn().mockRejectedValue(new Error('invalid input'))
    render(<AiSettingsPane isOffline={false} onLoad={onLoad} onSave={onSave} />)
    expect(await screen.findByRole('alert')).toHaveTextContent('server is down')
    fireEvent.click(screen.getByRole('button', { name: 'Retry' }))
    fireEvent.click(await screen.findByRole('button', { name: '8,000' }))
    expect(await screen.findByRole('alert')).toHaveTextContent('invalid input')
    expect(screen.getByRole('button', { name: '32,000' })).toHaveAttribute('aria-pressed', 'true')
  })

  it('loads once the connection is back', async () => {
    const onLoad = vi.fn(async () => settings)
    const { rerender } = render(<AiSettingsPane isOffline onLoad={onLoad} onSave={vi.fn()} />)
    expect(screen.getByText('Connect to the server to change AI settings.')).toBeInTheDocument()
    expect(onLoad).not.toHaveBeenCalled()
    rerender(<AiSettingsPane isOffline={false} onLoad={onLoad} onSave={vi.fn()} />)
    expect(await screen.findByRole('group', { name: 'Comparison text limit' })).toBeInTheDocument()
  })
})
