import { describe, expect, it, vi } from 'vitest'

interface NodeFsLike {
  readFileSync(path: string, encoding: 'utf8'): string
}

interface NodeProcessLike {
  cwd(): string
  getBuiltinModule?(id: string): NodeFsLike | undefined
}

const nodeProcess = (globalThis as { process?: NodeProcessLike }).process
const fs = nodeProcess?.getBuiltinModule?.('node:fs')
const swSource =
  fs && nodeProcess
    ? fs.readFileSync(`${nodeProcess.cwd()}/public/sw.js`, 'utf8')
    : ''

function stripLineComments(source: string): string {
  return source.replace(/\/\/.*$/gm, '')
}

function workerNavigation(origin: string, network?: unknown, caches?: unknown) {
  type FetchEvent = {
    request: { method: string; mode: string; url: string; formData: () => Promise<FormData | undefined> }
    respondWith: (response: Promise<Response> | Response) => void
  }
  let onFetch!: (event: FetchEvent) => void
  new Function('self', 'fetch', 'caches', swSource)({
    location: { origin },
    addEventListener(name: string, fn: typeof onFetch) {
      if (name === 'fetch') onFetch = fn
    },
  }, network, caches)
  return async (path: string, method = 'GET', form?: FormData) => {
    let response!: Promise<Response> | Response
    onFetch({
      request: { method, mode: 'navigate', url: origin + path, formData: async () => form },
      respondWith(value) { response = value },
    })
    return await response
  }
}

describe('service worker security hygiene', () => {
  it('bumps the API cache to v4 so stale social source responses are pruned', () => {
    expect(swSource).toContain("const API_CACHE = 'edition-api-v4'")
  })

  it('bumps the shell cache to v5 so pre-CSP cached shell HTML is evicted on activate', () => {
    expect(swSource).toContain("const SHELL_CACHE = 'edition-shell-v5'")
  })

  it('never caches /api/settings/ responses in CacheStorage', () => {
    expect(swSource).toContain(
      "!url.pathname.startsWith('/api/settings/')",
    )
  })

  it('never caches /api/social/sources responses in CacheStorage', () => {
    expect(swSource).toContain(
      "!url.pathname.startsWith('/api/social/sources')",
    )
    const start = swSource.indexOf("url.pathname.startsWith('/api/')")
    const end = swSource.indexOf(') {', start)
    expect(start).toBeGreaterThan(-1)
    expect(end).toBeGreaterThan(start)
    const predicate = new Function(
      'url',
      `return ${swSource.slice(start, end)}`,
    ) as unknown as (url: { pathname: string }) => boolean
    expect(predicate({ pathname: '/api/social/sources' })).toBe(false)
    expect(predicate({ pathname: '/api/social/sources/1' })).toBe(false)
    expect(predicate({ pathname: '/api/stream' })).toBe(true)
    expect(predicate({ pathname: '/api/stories/cluster/1/voices' })).toBe(true)
  })

  it.each(['/device', '/device/', '/device//', '/#share=1&title=Synthetic'])(
    'does not retain private navigation %s and can still open its shell offline',
    async (path) => {
      const origin = 'https://edition.test'
      const shell = new Response('shell')
      const cache = { match: vi.fn().mockResolvedValue(shell), put: vi.fn() }
      const network = vi.fn().mockResolvedValueOnce(shell).mockRejectedValueOnce(new Error('offline'))
      const navigate = workerNavigation(origin, network, { open: async () => cache })
      expect(await navigate(path)).toBe(shell)
      expect(await navigate(path)).toBe(shell)
      expect(cache.match.mock.calls).toEqual([['/index.html']])
      expect(cache.put).not.toHaveBeenCalled()
    },
  )

  it.each(['/', '/devices'])('still caches an ordinary shell navigation to %s', async (path) => {
    const origin = 'https://edition.test'
    const cache = { put: vi.fn().mockResolvedValue(undefined) }
    const navigate = workerNavigation(origin, async () => new Response('shell'), { open: async () => cache })
    await navigate(path)
    expect(cache.put).toHaveBeenCalledWith(
      expect.objectContaining({ url: origin + path }), expect.any(Response),
    )
  })

  it.each([
    '/api/auth/oidc/login',
    '/api/auth/oidc/callback?code=one-time&state=synthetic',
  ])('never intercepts server-handled navigation %s', async (path) => {
    const origin = 'https://edition.test'
    const network = vi.fn().mockResolvedValue(new Response('login'))
    const cache = { match: vi.fn(), put: vi.fn().mockResolvedValue(undefined) }
    const caches = { open: vi.fn().mockResolvedValue(cache) }
    const navigate = workerNavigation(origin, network, caches)
    expect(await navigate(path)).toBeUndefined()
    expect(network).not.toHaveBeenCalled()
    expect(caches.open).not.toHaveBeenCalled()
    expect(cache.put).not.toHaveBeenCalled()
  })

  it('accepts the manifest POST offline and redirects with only a fragment carrying the fields', async () => {
    const { share_target: target } = JSON.parse(
      fs!.readFileSync(`${nodeProcess!.cwd()}/public/manifest.webmanifest`, 'utf8'),
    )
    expect(target).toMatchObject({
      action: '/share', method: 'POST', enctype: 'application/x-www-form-urlencoded',
      params: { url: 'url', title: 'title', text: 'text' },
    })
    const origin = 'https://edition.test'
    // Network and Cache Storage are deliberately unavailable in this worker.
    const navigate = workerNavigation(origin)
    const form = new FormData()
    form.set('url', 'https://article.test/path?private=synthetic')
    form.set('title', 'Synthetic & title')
    form.set('text', 'Synthetic shared text')
    const redirect = await navigate(target.action, target.method, form)
    expect(redirect.status).toBe(303)
    const location = new URL(redirect.headers.get('Location')!)
    expect(location.origin + location.pathname + location.search).toBe(origin + '/')
    expect(Object.fromEntries(new URLSearchParams(location.hash.slice(1)))).toEqual({
      share: '1', ...Object.fromEntries(form),
    })
  })

  it('uses no Notification or push APIs', () => {
    const code = stripLineComments(swSource)
    expect(code).not.toMatch(/\bNotification\b/)
    expect(code).not.toMatch(/\bpushManager\b/)
    expect(code).not.toMatch(/\bshowNotification\b/)
    expect(code).not.toMatch(/\bPushManager\b/)
  })
})
