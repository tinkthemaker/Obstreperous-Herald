import {
  Component,
  useEffect,
  useRef,
  type ErrorInfo,
  type JSX,
  type ReactNode,
} from 'react'

export interface ChunkErrorBoundaryProps {
  onClose: () => void
  onReload?: () => void
  label?: string
  children: ReactNode
}

interface ChunkErrorBoundaryState {
  error: Error | null
}

const CHUNK_LOAD_ERROR_PATTERNS = [
  /failed to fetch dynamically imported module/i,
  /error loading dynamically imported module/i,
  /importing a module script failed/i,
  /loading chunk [\w-]+ failed/i,
  /chunkloaderror/i,
]

export function isChunkLoadError(error: unknown): boolean {
  if (!(error instanceof Error)) {
    return false
  }
  const text = `${error.name} ${error.message}`
  return CHUNK_LOAD_ERROR_PATTERNS.some((pattern) => pattern.test(text))
}

function ChunkErrorDialog({
  label,
  isChunkError,
  onClose,
  onReload,
}: {
  label: string
  isChunkError: boolean
  onClose: () => void
  onReload: () => void
}): JSX.Element {
  const closeButtonRef = useRef<HTMLButtonElement>(null)
  const reloadButtonRef = useRef<HTMLButtonElement>(null)
  const onCloseRef = useRef(onClose)

  useEffect(() => {
    onCloseRef.current = onClose
  }, [onClose])

  useEffect(() => {
    const previouslyFocused =
      document.activeElement instanceof HTMLElement ? document.activeElement : null
    reloadButtonRef.current?.focus()
    const handleKeyDown = (event: KeyboardEvent): void => {
      if (event.key === 'Escape') {
        event.preventDefault()
        event.stopPropagation()
        onCloseRef.current()
        return
      }
      if (event.key === 'Tab') {
        const closeButton = closeButtonRef.current
        const reloadButton = reloadButtonRef.current
        if (!closeButton || !reloadButton) return
        event.preventDefault()
        if (event.shiftKey) {
          if (document.activeElement === closeButton) {
            reloadButton.focus()
          } else {
            closeButton.focus()
          }
        } else if (document.activeElement === reloadButton) {
          closeButton.focus()
        } else {
          reloadButton.focus()
        }
      }
    }
    document.addEventListener('keydown', handleKeyDown)
    return () => {
      document.removeEventListener('keydown', handleKeyDown)
      previouslyFocused?.focus()
    }
  }, [])

  return (
    <div
      className="fixed inset-0 z-50 flex items-center justify-center bg-scrim safe-modal-centered backdrop-blur-[2px]"
      onClick={(event) => {
        if (event.target === event.currentTarget) onClose()
      }}
    >
      <div
        role="alertdialog"
        aria-modal="true"
        aria-labelledby="chunk-error-title"
        aria-describedby="chunk-error-description"
        className="w-full max-w-md rounded-xl border border-border bg-canvas p-5 shadow-2xl"
      >
        <h2
          id="chunk-error-title"
          className="text-base font-semibold tracking-[-0.015em] text-ink"
        >
          Couldn&apos;t open {label}
        </h2>
        <p
          id="chunk-error-description"
          className="mt-2 text-sm leading-relaxed text-muted"
        >
          {isChunkError
            ? 'Edition may have been updated since this tab was opened. Reload the page to load the latest version.'
            : 'Something went wrong while loading this view. Reload the page and try again.'}
        </p>
        <div className="mt-5 flex flex-wrap items-center justify-end gap-2">
          <button
            ref={closeButtonRef}
            type="button"
            onClick={onClose}
            className="inline-flex min-h-[44px] items-center rounded-lg border border-border bg-canvas px-3.5 text-[13px] font-medium text-prose transition-colors duration-150 hover:bg-surface-hover hover:text-ink focus-visible:outline-2 focus-visible:outline-offset-1 focus-visible:outline-cobalt sm:min-h-[36px]"
          >
            Close
          </button>
          <button
            ref={reloadButtonRef}
            type="button"
            onClick={onReload}
            className="inline-flex min-h-[44px] items-center rounded-lg bg-cobalt-fill px-4 text-[13px] font-medium text-white transition-colors duration-150 hover:bg-cobalt-fill-hover focus-visible:outline-2 focus-visible:outline-offset-1 focus-visible:outline-cobalt sm:min-h-[36px]"
          >
            Reload
          </button>
        </div>
      </div>
    </div>
  )
}

export class ChunkErrorBoundary extends Component<
  ChunkErrorBoundaryProps,
  ChunkErrorBoundaryState
> {
  state: ChunkErrorBoundaryState = { error: null }

  static getDerivedStateFromError(error: Error): ChunkErrorBoundaryState {
    return { error }
  }

  componentDidCatch(_error: Error, _info: ErrorInfo): void {
    // Error is rendered as a recoverable reload dialog instead of crashing the app.
  }

  private handleClose = (): void => {
    this.setState({ error: null })
    this.props.onClose()
  }

  private handleReload = (): void => {
    if (this.props.onReload) {
      this.props.onReload()
      return
    }
    window.location.reload()
  }

  render(): ReactNode {
    if (this.state.error) {
      return (
        <ChunkErrorDialog
          label={this.props.label ?? 'this dialog'}
          isChunkError={isChunkLoadError(this.state.error)}
          onClose={this.handleClose}
          onReload={this.handleReload}
        />
      )
    }
    return this.props.children
  }
}
