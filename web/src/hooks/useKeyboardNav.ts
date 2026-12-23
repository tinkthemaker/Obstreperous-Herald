import { useEffect, useRef } from 'react'
import type { MutableRefObject } from 'react'

export interface FocusTarget {
  itemIndex: number
  /** null = top-level card (cluster summary or standalone post); 0..N-1 = nested sub-article. */
  subIndex: number | null
}

export function focusKey(target: FocusTarget): string {
  return target.subIndex === null
    ? `item-${target.itemIndex}`
    : `sub-${target.itemIndex}-${target.subIndex}`
}

export interface ScrollAdapter {
  viewportHeight: () => number
  scrollY: () => number
  scrollBy: (deltaY: number) => void
  scrollNodeIntoView: (node: HTMLElement) => void
}

export const defaultScrollAdapter: ScrollAdapter = {
  viewportHeight: () => window.innerHeight,
  scrollY: () => window.scrollY,
  scrollBy: (deltaY) => {
    window.scrollBy({ top: deltaY, behavior: 'smooth' })
  },
  scrollNodeIntoView: (node) => {
    if (typeof node.scrollIntoView === 'function') {
      node.scrollIntoView({ block: 'start' })
    }
  },
}

export interface KeyboardNavOptions {
  enabled?: boolean
  focus: FocusTarget
  itemCount: number
  getSubCount: (itemIndex: number) => number
  onFocusChange: (target: FocusTarget) => void
  /** Called with the card being left when linear focus moves forward. */
  onAdvancePast: (itemIndex: number) => void
  onExpand: () => void
  onCollapse: () => void
  onToggleOpen: () => void
  onToggleRead: () => void
  onToggleSave: () => void
  onToggleInto: () => void
  onToggleNotInto: () => void
  onOpenOriginal: () => void
  onToggleCompare: () => void
  onToggleSort: () => void
  onMarkAllRead: () => void
  onJumpAllUnread: () => void
  onJumpSaved: () => void
  onJumpFrontPage: () => void
  onOpenQuickSwitcher: () => void
  onFocusSearch: () => void
  onToggleShortcuts: () => void
  onEscape: () => void
  navLock?: MutableRefObject<boolean>
  scroll?: ScrollAdapter
  lockDurationMs?: number
}

const STICKY_HEADER_BOTTOM = 64
const HEADER_SLACK = 12
const VIEWPORT_BOTTOM_SLACK = 24
const PAGE_FRACTION = 0.78

function isEditableTarget(target: EventTarget | null): boolean {
  return (
    target instanceof HTMLInputElement ||
    target instanceof HTMLTextAreaElement ||
    target instanceof HTMLSelectElement ||
    (target instanceof HTMLElement && target.isContentEditable)
  )
}

function nodeFor(target: FocusTarget): HTMLElement | null {
  if (typeof document === 'undefined') return null
  return document.querySelector<HTMLElement>(
    `[data-focus-key="${focusKey(target)}"]`,
  )
}

function scrollAdapter(options: KeyboardNavOptions): ScrollAdapter {
  return options.scroll ?? defaultScrollAdapter
}

function lockScroll(options: KeyboardNavOptions): void {
  const lock = options.navLock
  if (!lock) return
  lock.current = true
  window.setTimeout(() => {
    lock.current = false
  }, options.lockDurationMs ?? 350)
}

function reveal(options: KeyboardNavOptions, target: FocusTarget): void {
  const node = nodeFor(target)
  if (!node) return
  scrollAdapter(options).scrollNodeIntoView(node)
  lockScroll(options)
}

function stepDown(options: KeyboardNavOptions): void {
  const { focus } = options
  if (options.itemCount <= 0) return
  const scroll = scrollAdapter(options)
  const node = nodeFor(focus)
  if (node) {
    const rect = node.getBoundingClientRect()
    if (rect.bottom > scroll.viewportHeight() + VIEWPORT_BOTTOM_SLACK) {
      scroll.scrollBy(Math.round(scroll.viewportHeight() * PAGE_FRACTION))
      lockScroll(options)
      return
    }
  }

  const subCount = options.getSubCount(focus.itemIndex)
  let target: FocusTarget | null = null
  if (focus.subIndex === null) {
    if (subCount > 0) {
      target = { itemIndex: focus.itemIndex, subIndex: 0 }
    } else if (focus.itemIndex < options.itemCount - 1) {
      target = { itemIndex: focus.itemIndex + 1, subIndex: null }
    }
  } else if (focus.subIndex < subCount - 1) {
    target = { itemIndex: focus.itemIndex, subIndex: focus.subIndex + 1 }
  } else if (focus.itemIndex < options.itemCount - 1) {
    target = { itemIndex: focus.itemIndex + 1, subIndex: null }
  }

  if (!target) return
  if (target.itemIndex !== focus.itemIndex) {
    options.onAdvancePast(focus.itemIndex)
  }
  options.onFocusChange(target)
  reveal(options, target)
}

function stepUp(options: KeyboardNavOptions): void {
  const { focus } = options
  if (options.itemCount <= 0) return
  const scroll = scrollAdapter(options)
  const node = nodeFor(focus)
  if (node) {
    const rect = node.getBoundingClientRect()
    const headerLimit = STICKY_HEADER_BOTTOM - HEADER_SLACK
    if (rect.top < headerLimit) {
      const maxUp = Math.max(0, Math.round(-rect.top))
      const delta = Math.min(
        Math.round(scroll.viewportHeight() * PAGE_FRACTION),
        maxUp,
      )
      if (delta > 0) {
        scroll.scrollBy(-delta)
        lockScroll(options)
        return
      }
    }
  }

  let target: FocusTarget | null = null
  if (focus.subIndex === null) {
    if (focus.itemIndex > 0) {
      const previousIndex = focus.itemIndex - 1
      const subCount = options.getSubCount(previousIndex)
      target = {
        itemIndex: previousIndex,
        subIndex: subCount > 0 ? subCount - 1 : null,
      }
    }
  } else if (focus.subIndex > 0) {
    target = { itemIndex: focus.itemIndex, subIndex: focus.subIndex - 1 }
  } else {
    target = { itemIndex: focus.itemIndex, subIndex: null }
  }

  if (!target) return
  options.onFocusChange(target)
  reveal(options, target)
}

function jumpStory(options: KeyboardNavOptions, delta: 1 | -1): void {
  if (options.itemCount <= 0) return
  const { focus } = options
  const nextIndex = Math.min(
    Math.max(focus.itemIndex + delta, 0),
    options.itemCount - 1,
  )
  if (nextIndex === focus.itemIndex) return
  if (delta > 0) {
    options.onAdvancePast(focus.itemIndex)
  }
  const target: FocusTarget = { itemIndex: nextIndex, subIndex: null }
  options.onFocusChange(target)
  reveal(options, target)
}

/**
 * Global reader keyboard engine. One document listener reads the latest
 * options through a ref, so changing callbacks never re-binds it. `j`/`k`
 * smart-page through tall cards and then step linearly through the visible
 * focus targets; `n`/`p` jump story to story.
 */
export function useKeyboardNav(options: KeyboardNavOptions): void {
  const optionsRef = useRef(options)

  useEffect(() => {
    optionsRef.current = options
  })

  useEffect(() => {
    let pendingG = false

    const handleKeyDown = (event: KeyboardEvent): void => {
      const opts = optionsRef.current
      if (opts.enabled === false) {
        pendingG = false
        return
      }
      if (event.ctrlKey || event.metaKey || event.altKey) {
        return
      }

      // Escape is the one shortcut that still works inside an editable control.
      if (event.key === 'Escape') {
        pendingG = false
        opts.onEscape()
        return
      }
      if (isEditableTarget(event.target)) {
        return
      }

      if (pendingG) {
        pendingG = false
        if (event.key === 'a') {
          opts.onJumpAllUnread()
          return
        }
        if (event.key === 's') {
          opts.onJumpSaved()
          return
        }
        if (event.key === 'h') {
          opts.onJumpFrontPage()
          return
        }
        if (event.key === 't') {
          opts.onOpenQuickSwitcher()
          return
        }
        // Any other key cancels the chord and falls through to normal bindings.
      }

      if (event.key === 'A' || (event.key === 'a' && event.shiftKey)) {
        opts.onMarkAllRead()
        return
      }

      switch (event.key) {
        case 'j':
          if (event.shiftKey) {
            jumpStory(opts, 1)
          } else {
            stepDown(opts)
          }
          break
        case 'J':
          jumpStory(opts, 1)
          break
        case 'k':
          if (event.shiftKey) {
            jumpStory(opts, -1)
          } else {
            stepUp(opts)
          }
          break
        case 'K':
          jumpStory(opts, -1)
          break
        case 'n':
          jumpStory(opts, 1)
          break
        case 'p':
          jumpStory(opts, -1)
          break
        case 'ArrowRight':
          opts.onExpand()
          break
        case 'ArrowLeft':
          opts.onCollapse()
          break
        case 'o':
        case 'Enter':
          opts.onToggleOpen()
          break
        case 'm':
          opts.onToggleRead()
          break
        case 's':
          opts.onToggleSave()
          break
        case '+':
        case '=':
          opts.onToggleInto()
          break
        case '-':
          opts.onToggleNotInto()
          break
        case 'v':
          opts.onOpenOriginal()
          break
        case 'c':
          opts.onToggleCompare()
          break
        case 'r':
          opts.onToggleSort()
          break
        case 'g':
          pendingG = true
          break
        case '/':
          event.preventDefault()
          opts.onFocusSearch()
          break
        case '?':
          opts.onToggleShortcuts()
          break
        default:
          break
      }
    }

    document.addEventListener('keydown', handleKeyDown)
    return () => {
      document.removeEventListener('keydown', handleKeyDown)
    }
  }, [])
}
