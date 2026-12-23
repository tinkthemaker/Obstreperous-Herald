export interface ShortcutsModalProps {
  open: boolean
  onClose: () => void
}

interface ShortcutRow {
  keys: string[]
  description: string
}

interface ShortcutGroup {
  title: string
  rows: ShortcutRow[]
}

const SHORTCUT_GROUPS: ShortcutGroup[] = [
  {
    title: 'Navigation',
    rows: [
      {
        keys: ['j'],
        description: 'Smart-page down a tall card, then step to the next card or source',
      },
      {
        keys: ['k'],
        description: 'Smart-page up a tall card, then step back without marking read',
      },
      {
        keys: ['n', 'Shift+J'],
        description: 'Jump to the next story and mark the skipped one read',
      },
      { keys: ['p', 'Shift+K'], description: 'Jump to the previous story' },
      {
        keys: ['→'],
        description: 'Open the focused sub-article or essay',
      },
      {
        keys: ['←'],
        description: 'Collapse the focused source, then step back to its summary',
      },
      {
        keys: ['o', 'Enter'],
        description: 'Toggle the focused item, or fold a cluster sources list',
      },
    ],
  },
  {
    title: 'Triage',
    rows: [
      { keys: ['m'], description: 'Toggle read / unread' },
      { keys: ['s'], description: 'Toggle saved' },
      { keys: ['+', '='], description: 'More like this (boost topic and similar posts)' },
      {
        keys: ['-'],
        description: 'Less like this (mute to a 1-line strip, stays unread)',
      },
      { keys: ['v'], description: 'Open the original in a new tab' },
      { keys: ['c'], description: 'Compare how the sources in a story cover it' },
    ],
  },
  {
    title: 'Stream',
    rows: [
      { keys: ['r'], description: 'Toggle ranked / chronological order' },
      { keys: ['Shift+A'], description: 'Mark all unread in the stream as read' },
    ],
  },
  {
    title: 'Jump',
    rows: [
      { keys: ['g h'], description: 'Jump to Front Page' },
      { keys: ['g a'], description: 'Jump to All Unread' },
      { keys: ['g s'], description: 'Jump to Saved' },
      { keys: ['g t'], description: 'Open the quick topic / feed switcher' },
      { keys: ['/'], description: 'Focus search' },
    ],
  },
  {
    title: 'Help',
    rows: [
      { keys: ['?'], description: 'Show this keyboard shortcut sheet' },
      {
        keys: ['Esc'],
        description: 'Collapse the focused item or close a modal / palette',
      },
    ],
  },
]

export function ShortcutsModal({ open, onClose }: ShortcutsModalProps) {
  if (!open) {
    return null
  }

  return (
    <div
      className="fixed inset-0 z-50 flex items-center justify-center bg-scrim safe-modal-centered backdrop-blur-[2px]"
      onClick={(event) => {
        if (event.target === event.currentTarget) onClose()
      }}
    >
      <div
        role="dialog"
        aria-modal="true"
        aria-label="Keyboard shortcuts"
        className="max-h-[85vh] w-full max-w-2xl overflow-y-auto rounded-xl border border-border bg-canvas p-6 shadow-2xl"
      >
        <div className="mb-5 flex items-center justify-between border-b border-border pb-3.5">
          <h2 className="text-base font-semibold tracking-[-0.015em] text-ink">
            Keyboard shortcuts
          </h2>
          <button
            type="button"
            aria-label="Close keyboard shortcuts"
            onClick={onClose}
            className="flex h-8 w-8 items-center justify-center rounded-md text-lg leading-none text-muted transition-colors duration-150 hover:bg-surface-hover hover:text-ink"
          >
            ×
          </button>
        </div>
        <div className="grid gap-6 sm:grid-cols-2">
          {SHORTCUT_GROUPS.map((group) => (
            <section key={group.title}>
              <h3 className="mb-2.5 text-[13px] font-medium text-subtle">
                {group.title}
              </h3>
              <dl className="space-y-2.5">
                {group.rows.map((row) => (
                  <div key={row.description} className="flex items-start justify-between gap-4">
                    <dt className="flex flex-shrink-0 gap-1">
                      {row.keys.map((key) => (
                        <kbd
                          key={key}
                          className="rounded-md border border-border bg-surface px-1.5 py-0.5 text-[13px] font-medium text-prose shadow-[0_1px_0_var(--color-border)]"
                        >
                          {key}
                        </kbd>
                      ))}
                    </dt>
                    <dd className="text-right text-[13px] leading-snug text-muted">
                      {row.description}
                    </dd>
                  </div>
                ))}
              </dl>
            </section>
          ))}
        </div>
      </div>
    </div>
  )
}
