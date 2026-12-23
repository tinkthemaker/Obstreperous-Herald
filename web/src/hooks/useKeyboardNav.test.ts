import { act, renderHook } from '@testing-library/react'
import { afterEach, describe, expect, it, vi } from 'vitest'
import { focusKey, useKeyboardNav } from './useKeyboardNav'
import type {
  FocusTarget,
  KeyboardNavOptions,
  ScrollAdapter,
} from './useKeyboardNav'

function makeCallbacks() {
  return {
    onFocusChange: vi.fn<(target: FocusTarget) => void>(),
    onAdvancePast: vi.fn<(itemIndex: number) => void>(),
    onExpand: vi.fn<() => void>(),
    onCollapse: vi.fn<() => void>(),
    onToggleOpen: vi.fn<() => void>(),
    onToggleRead: vi.fn<() => void>(),
    onToggleSave: vi.fn<() => void>(),
    onToggleInto: vi.fn<() => void>(),
    onToggleNotInto: vi.fn<() => void>(),
    onOpenOriginal: vi.fn<() => void>(),
    onToggleCompare: vi.fn<() => void>(),
    onToggleSort: vi.fn<() => void>(),
    onMarkAllRead: vi.fn<() => void>(),
    onJumpAllUnread: vi.fn<() => void>(),
    onJumpSaved: vi.fn<() => void>(),
    onJumpFrontPage: vi.fn<() => void>(),
    onOpenQuickSwitcher: vi.fn<() => void>(),
    onFocusSearch: vi.fn<() => void>(),
    onToggleShortcuts: vi.fn<() => void>(),
    onEscape: vi.fn<() => void>(),
  }
}

type Callbacks = ReturnType<typeof makeCallbacks>

function makeScroll(
  options: { viewportHeight?: number; scrollY?: number } = {},
): ScrollAdapter & {
  viewportHeight: ReturnType<typeof vi.fn>
  scrollY: ReturnType<typeof vi.fn>
  scrollBy: ReturnType<typeof vi.fn>
  scrollNodeIntoView: ReturnType<typeof vi.fn>
} {
  return {
    viewportHeight: vi.fn(() => options.viewportHeight ?? 800),
    scrollY: vi.fn(() => options.scrollY ?? 0),
    scrollBy: vi.fn<(deltaY: number) => void>(),
    scrollNodeIntoView: vi.fn<(node: HTMLElement) => void>(),
  }
}

const mounted: HTMLElement[] = []

function mountTarget(
  key: string,
  rect: { top: number; bottom: number },
): HTMLElement {
  const node = document.createElement('div')
  node.setAttribute('data-focus-key', key)
  node.getBoundingClientRect = () =>
    ({
      top: rect.top,
      bottom: rect.bottom,
      height: rect.bottom - rect.top,
      left: 0,
      right: 0,
      width: 0,
      x: 0,
      y: rect.top,
      toJSON: () => ({}),
    }) as DOMRect
  document.body.appendChild(node)
  mounted.push(node)
  return node
}

interface SetupResult {
  callbacks: Callbacks
  options: KeyboardNavOptions
  scroll: ReturnType<typeof makeScroll>
  navLock: { current: boolean }
  send: (key: string, init?: KeyboardEventInit) => KeyboardEvent
  rerender: () => void
}

function setup(overrides: Partial<KeyboardNavOptions> = {}): SetupResult {
  const callbacks = makeCallbacks()
  const scroll = (overrides.scroll as ReturnType<typeof makeScroll>) ?? makeScroll()
  const navLock = overrides.navLock ?? { current: false }
  const options: KeyboardNavOptions = {
    focus: { itemIndex: 0, subIndex: null },
    itemCount: 3,
    getSubCount: (index) => (index === 1 ? 2 : 0),
    scroll,
    navLock,
    ...callbacks,
    ...overrides,
  }
  const view = renderHook(() => useKeyboardNav(options))
  const send = (key: string, init: KeyboardEventInit = {}): KeyboardEvent => {
    const event = new KeyboardEvent('keydown', {
      key,
      bubbles: true,
      cancelable: true,
      ...init,
    })
    act(() => {
      document.dispatchEvent(event)
    })
    const calls = callbacks.onFocusChange.mock.calls
    if (calls.length > 0) {
      options.focus = calls[calls.length - 1][0]
    }
    view.rerender()
    return event
  }
  return {
    callbacks,
    options,
    scroll,
    navLock,
    send,
    rerender: view.rerender,
  }
}

afterEach(() => {
  for (const node of mounted.splice(0)) {
    node.remove()
  }
  document.body.innerHTML = ''
  vi.restoreAllMocks()
})

describe('focusKey', () => {
  it('names the top-level card and nested sub-article focus nodes', () => {
    expect(focusKey({ itemIndex: 0, subIndex: null })).toBe('item-0')
    expect(focusKey({ itemIndex: 2, subIndex: 1 })).toBe('sub-2-1')
  })
})

describe('useKeyboardNav', () => {
  it('j steps from a short card to the next story and marks the passed card', () => {
    const { callbacks, scroll, send } = setup()
    const next = mountTarget('item-1', { top: 0, bottom: 200 })

    send('j')

    expect(callbacks.onFocusChange).toHaveBeenCalledWith({
      itemIndex: 1,
      subIndex: null,
    })
    expect(callbacks.onAdvancePast).toHaveBeenCalledWith(0)
    expect(scroll.scrollNodeIntoView).toHaveBeenCalledWith(next)
  })

  it('j descends into visible cluster sources and then onto the next story', () => {
    const { callbacks, send } = setup({ focus: { itemIndex: 1, subIndex: null } })
    mountTarget('item-1', { top: 0, bottom: 200 })

    send('j')
    expect(callbacks.onFocusChange).toHaveBeenLastCalledWith({
      itemIndex: 1,
      subIndex: 0,
    })
    expect(callbacks.onAdvancePast).not.toHaveBeenCalled()

    send('j')
    expect(callbacks.onFocusChange).toHaveBeenLastCalledWith({
      itemIndex: 1,
      subIndex: 1,
    })
    expect(callbacks.onAdvancePast).not.toHaveBeenCalled()

    send('j')
    expect(callbacks.onFocusChange).toHaveBeenLastCalledWith({
      itemIndex: 2,
      subIndex: null,
    })
    expect(callbacks.onAdvancePast).toHaveBeenCalledWith(1)
  })

  it('j smart-pages when the focused card extends below the viewport', () => {
    const { callbacks, scroll, navLock, send } = setup({
      focus: { itemIndex: 1, subIndex: null },
    })
    mountTarget('item-1', { top: -100, bottom: 900 })

    send('j')

    expect(scroll.scrollBy).toHaveBeenCalledWith(624)
    expect(callbacks.onFocusChange).not.toHaveBeenCalled()
    expect(navLock.current).toBe(true)
  })

  it('j steps instead of paging when the card bottom is within the slack', () => {
    const { callbacks, scroll, send } = setup()
    mountTarget('item-0', { top: 0, bottom: 824 })

    send('j')

    expect(scroll.scrollBy).not.toHaveBeenCalled()
    expect(callbacks.onFocusChange).toHaveBeenCalledWith({
      itemIndex: 1,
      subIndex: null,
    })
  })

  it('k smart-pages up clamped to the focused card top', () => {
    const { callbacks, scroll, navLock, send } = setup({
      focus: { itemIndex: 1, subIndex: null },
      scroll: makeScroll({ scrollY: 1000 }),
    })
    mountTarget('item-1', { top: -300, bottom: 500 })

    send('k')

    expect(scroll.scrollBy).toHaveBeenCalledWith(-300)
    expect(callbacks.onFocusChange).not.toHaveBeenCalled()
    expect(navLock.current).toBe(true)
  })

  it('k steps up linearly through sources and never marks anything read', () => {
    const { callbacks, scroll, send } = setup({
      focus: { itemIndex: 1, subIndex: 1 },
    })
    mountTarget('sub-1-1', { top: 100, bottom: 200 })

    send('k')
    expect(callbacks.onFocusChange).toHaveBeenLastCalledWith({
      itemIndex: 1,
      subIndex: 0,
    })

    send('k')
    expect(callbacks.onFocusChange).toHaveBeenLastCalledWith({
      itemIndex: 1,
      subIndex: null,
    })

    send('k')
    expect(callbacks.onFocusChange).toHaveBeenLastCalledWith({
      itemIndex: 0,
      subIndex: null,
    })
    expect(callbacks.onAdvancePast).not.toHaveBeenCalled()
    expect(scroll.scrollBy).not.toHaveBeenCalled()
  })

  it('k does nothing at the first story', () => {
    const { callbacks, send } = setup()
    mountTarget('item-0', { top: 100, bottom: 200 })

    send('k')

    expect(callbacks.onFocusChange).not.toHaveBeenCalled()
  })

  it('n and p jump story to story and mark forward skips read', () => {
    const { callbacks, send } = setup({
      focus: { itemIndex: 1, subIndex: 0 },
    })

    send('n')
    expect(callbacks.onFocusChange).toHaveBeenLastCalledWith({
      itemIndex: 2,
      subIndex: null,
    })
    expect(callbacks.onAdvancePast).toHaveBeenCalledWith(1)

    callbacks.onAdvancePast.mockClear()
    send('p')
    expect(callbacks.onFocusChange).toHaveBeenLastCalledWith({
      itemIndex: 1,
      subIndex: null,
    })
    expect(callbacks.onAdvancePast).not.toHaveBeenCalled()
  })

  it('n clamps at the last story', () => {
    const { callbacks, send } = setup({
      focus: { itemIndex: 2, subIndex: null },
    })

    send('n')

    expect(callbacks.onFocusChange).not.toHaveBeenCalled()
  })

  it('Shift+J and Shift+K jump stories', () => {
    const { callbacks, send } = setup()

    send('J')
    expect(callbacks.onFocusChange).toHaveBeenLastCalledWith({
      itemIndex: 1,
      subIndex: null,
    })
    expect(callbacks.onAdvancePast).toHaveBeenCalledWith(0)

    send('K')
    expect(callbacks.onFocusChange).toHaveBeenLastCalledWith({
      itemIndex: 0,
      subIndex: null,
    })
  })

  it('ArrowRight and ArrowLeft delegate open and collapse', () => {
    const { callbacks, send } = setup()

    send('ArrowRight')
    expect(callbacks.onExpand).toHaveBeenCalledTimes(1)

    send('ArrowLeft')
    expect(callbacks.onCollapse).toHaveBeenCalledTimes(1)
  })

  it('o and Enter toggle the focused node open', () => {
    const { callbacks, send } = setup()

    send('o')
    send('Enter')

    expect(callbacks.onToggleOpen).toHaveBeenCalledTimes(2)
  })

  it('m, s, +, =, -, v and r invoke their callbacks', () => {
    const { callbacks, send } = setup()

    send('m')
    send('s')
    send('+')
    send('=')
    send('-')
    send('v')
    send('c')
    send('c', { ctrlKey: true })
    send('r')

    expect(callbacks.onToggleRead).toHaveBeenCalledTimes(1)
    expect(callbacks.onToggleSave).toHaveBeenCalledTimes(1)
    expect(callbacks.onToggleCompare).toHaveBeenCalledTimes(1)
    expect(callbacks.onToggleInto).toHaveBeenCalledTimes(2)
    expect(callbacks.onToggleNotInto).toHaveBeenCalledTimes(1)
    expect(callbacks.onOpenOriginal).toHaveBeenCalledTimes(1)
    expect(callbacks.onToggleSort).toHaveBeenCalledTimes(1)
  })

  it('Shift+A marks all read only with shift', () => {
    const { callbacks, send } = setup()

    send('A', { shiftKey: true })
    expect(callbacks.onMarkAllRead).toHaveBeenCalledTimes(1)

    send('a')
    expect(callbacks.onMarkAllRead).toHaveBeenCalledTimes(1)

    send('a', { shiftKey: true })
    expect(callbacks.onMarkAllRead).toHaveBeenCalledTimes(2)
  })

  it('g chords jump to Front Page, all unread, saved, and the quick switcher', () => {
    const { callbacks, send } = setup()

    send('g')
    expect(callbacks.onJumpFrontPage).not.toHaveBeenCalled()
    send('h')
    expect(callbacks.onJumpFrontPage).toHaveBeenCalledTimes(1)

    send('g')
    expect(callbacks.onJumpAllUnread).not.toHaveBeenCalled()
    send('a')
    expect(callbacks.onJumpAllUnread).toHaveBeenCalledTimes(1)

    send('g')
    send('s')
    expect(callbacks.onJumpSaved).toHaveBeenCalledTimes(1)

    send('g')
    send('t')
    expect(callbacks.onOpenQuickSwitcher).toHaveBeenCalledTimes(1)
  })

  it('clears a pending g chord when another key arrives', () => {
    const { callbacks, send } = setup()

    send('g')
    send('m')
    expect(callbacks.onToggleRead).toHaveBeenCalledTimes(1)
    expect(callbacks.onJumpAllUnread).not.toHaveBeenCalled()

    send('a')
    expect(callbacks.onJumpAllUnread).not.toHaveBeenCalled()
  })

  it('/ focuses search and prevents the browser default', () => {
    const { callbacks, send } = setup()

    const event = send('/')
    expect(callbacks.onFocusSearch).toHaveBeenCalledTimes(1)
    expect(event.defaultPrevented).toBe(true)
  })

  it('? opens shortcuts and Escape calls onEscape', () => {
    const { callbacks, send } = setup()

    send('?')
    expect(callbacks.onToggleShortcuts).toHaveBeenCalledTimes(1)

    send('Escape')
    expect(callbacks.onEscape).toHaveBeenCalledTimes(1)
  })

  it('ignores shortcuts while ctrl, meta, or alt is held', () => {
    const { callbacks, send } = setup()

    send('m', { ctrlKey: true })
    send('s', { metaKey: true })
    send('r', { altKey: true })
    send('j', { ctrlKey: true })
    send('ArrowRight', { metaKey: true })

    expect(callbacks.onToggleRead).not.toHaveBeenCalled()
    expect(callbacks.onToggleSave).not.toHaveBeenCalled()
    expect(callbacks.onToggleSort).not.toHaveBeenCalled()
    expect(callbacks.onFocusChange).not.toHaveBeenCalled()
    expect(callbacks.onExpand).not.toHaveBeenCalled()
  })

  it('does nothing when disabled', () => {
    const { callbacks, send } = setup({ enabled: false })

    send('j')
    send('m')
    send('/')
    send('Escape')
    send('ArrowLeft')

    expect(callbacks.onFocusChange).not.toHaveBeenCalled()
    expect(callbacks.onToggleRead).not.toHaveBeenCalled()
    expect(callbacks.onFocusSearch).not.toHaveBeenCalled()
    expect(callbacks.onEscape).not.toHaveBeenCalled()
    expect(callbacks.onCollapse).not.toHaveBeenCalled()
  })

  it('TestShortcutsIgnoredInsideInputs', () => {
    const { callbacks, send } = setup()
    const input = document.createElement('input')
    const textarea = document.createElement('textarea')
    document.body.append(input, textarea)

    input.focus()
    expect(document.activeElement).toBe(input)
    for (const key of [
      'j',
      'k',
      'n',
      'p',
      'o',
      'Enter',
      'ArrowRight',
      'ArrowLeft',
      'm',
      's',
      '+',
      '=',
      '-',
      'v',
      'c',
      'r',
      'A',
      '/',
      '?',
    ]) {
      input.dispatchEvent(
        new KeyboardEvent('keydown', {
          key,
          bubbles: true,
          shiftKey: key === 'A',
        }),
      )
    }

    textarea.focus()
    for (const key of ['j', 'm', '-', 'r', 'ArrowRight']) {
      textarea.dispatchEvent(
        new KeyboardEvent('keydown', { key, bubbles: true }),
      )
    }

    expect(callbacks.onFocusChange).not.toHaveBeenCalled()
    expect(callbacks.onToggleOpen).not.toHaveBeenCalled()
    expect(callbacks.onExpand).not.toHaveBeenCalled()
    expect(callbacks.onToggleRead).not.toHaveBeenCalled()
    expect(callbacks.onToggleSave).not.toHaveBeenCalled()
    expect(callbacks.onToggleInto).not.toHaveBeenCalled()
    expect(callbacks.onToggleNotInto).not.toHaveBeenCalled()
    expect(callbacks.onOpenOriginal).not.toHaveBeenCalled()
    expect(callbacks.onToggleSort).not.toHaveBeenCalled()
    expect(callbacks.onMarkAllRead).not.toHaveBeenCalled()
    expect(callbacks.onFocusSearch).not.toHaveBeenCalled()
    expect(callbacks.onToggleShortcuts).not.toHaveBeenCalled()
    expect(callbacks.onEscape).not.toHaveBeenCalled()

    const escape = new KeyboardEvent('keydown', { key: 'Escape', bubbles: true })
    act(() => {
      input.dispatchEvent(escape)
    })
    expect(callbacks.onEscape).toHaveBeenCalledTimes(1)

    // send is unused here, keep the reference explicit for the linter
    void send
  })

  it('uses the latest options without rebinding the listener', () => {
    const { callbacks, options, rerender } = setup()
    const latestToggleRead = vi.fn<() => void>()

    options.onToggleRead = latestToggleRead
    rerender()

    const event = new KeyboardEvent('keydown', { key: 'm', bubbles: true })
    act(() => {
      document.dispatchEvent(event)
    })
    expect(callbacks.onToggleRead).not.toHaveBeenCalled()
    expect(latestToggleRead).toHaveBeenCalledTimes(1)
  })

  it('removes the document listener on unmount', () => {
    const navLock = { current: false }
    const callbacks = makeCallbacks()
    const options: KeyboardNavOptions = {
      focus: { itemIndex: 0, subIndex: null },
      itemCount: 3,
      getSubCount: () => 0,
      ...callbacks,
      navLock,
    }
    const { unmount } = renderHook(() => useKeyboardNav(options))

    unmount()
    const event = new KeyboardEvent('keydown', { key: 'j', bubbles: true })
    act(() => {
      document.dispatchEvent(event)
    })

    expect(callbacks.onFocusChange).not.toHaveBeenCalled()
    expect(callbacks.onToggleRead).not.toHaveBeenCalled()
  })
})
