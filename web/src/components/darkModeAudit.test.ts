import { describe, expect, it } from 'vitest'

interface DirentLike {
  name: string
  isDirectory(): boolean
  isFile(): boolean
}

interface NodeFsLike {
  readFileSync(path: string, encoding: 'utf8'): string
  readdirSync(path: string, options: { withFileTypes: true }): DirentLike[]
}

interface NodePathLike {
  join(...parts: string[]): string
  relative(from: string, to: string): string
}

interface NodeProcessLike {
  cwd(): string
  getBuiltinModule?(id: string): unknown
}

const nodeProcess = (globalThis as { process?: NodeProcessLike }).process

function nodeBuiltin<T>(id: string): T | undefined {
  return nodeProcess?.getBuiltinModule?.(id) as T | undefined
}

const fs = nodeBuiltin<NodeFsLike>('node:fs')
const path = nodeBuiltin<NodePathLike>('node:path')
const srcRoot = `${nodeProcess?.cwd() ?? ''}/src`

/**
 * Every production .tsx file under src must use the semantic dark-aware
 * palette defined in src/styles.css. A hardcoded light-only Tailwind color
 * in any of them will silently look wrong in dark mode, so this audit walks
 * the tree instead of trusting a hand-maintained list.
 */
function discoverProductionTsx(): string[] {
  if (!fs || !path) return []
  const walk = (dir: string): string[] =>
    fs.readdirSync(dir, { withFileTypes: true }).flatMap((entry) => {
      const full = path.join(dir, entry.name)
      if (entry.isDirectory()) return walk(full)
      if (!entry.isFile() || !entry.name.endsWith('.tsx')) return []
      if (entry.name.endsWith('.test.tsx')) return []
      // Windows separates folders with backslashes.
      return [path.relative(srcRoot, full).replaceAll('\\', '/')]
    })
  return walk(srcRoot).sort()
}

const productionFiles = discoverProductionTsx()

const requiredProductionFiles = [
  'App.tsx',
  'main.tsx',
  'components/ComparePanel.tsx',
  'components/DeviceApproveScreen.tsx',
  'components/ExpandedArticle.tsx',
  'components/FeedsSettingsPane.tsx',
  'components/FrontPage.tsx',
  'components/Icons.tsx',
  'components/LoginScreen.tsx',
  'components/MobileTabBar.tsx',
  'components/PasskeyPromptModal.tsx',
  'components/PreviousCoveragePanel.tsx',
  'components/QuickSwitcher.tsx',
  'components/SaveUrlBar.tsx',
  'components/SettingsModal.tsx',
  'components/SetupScreen.tsx',
  'components/ShortcutsModal.tsx',
  'components/Sidebar.tsx',
  'components/SocialSettingsPane.tsx',
  'components/StoryCard.tsx',
  'components/StoryContextPanel.tsx',
  'components/StreamList.tsx',
  'components/SubArticleRow.tsx',
  'components/TopicManagerModal.tsx',
] as const

interface ForbiddenColorRule {
  description: string
  pattern: RegExp
  unless?: RegExp
}

const forbiddenColorRules: ForbiddenColorRule[] = [
  { description: 'opaque white background', pattern: /\bbg-white\b/ },
  { description: 'ink-tinted modal scrim', pattern: /\bbg-ink\// },
  { description: 'black modal scrim', pattern: /\bbg-black\// },
  {
    description: 'zinc palette utility',
    pattern: /\b(?:bg|text|border|divide)-zinc-/,
  },
  {
    description: 'red soft or solid fill',
    pattern: /\b(?:bg|border)-red-(?:50|100|200|600|700)\b/,
  },
  { description: 'red text', pattern: /\btext-red-(?:600|700)\b/ },
  {
    description: 'amber warning banner surface',
    pattern: /\bbg-amber-50\b/,
  },
  {
    description: 'amber warning banner text',
    pattern: /\btext-amber-800\b/,
  },
  { description: 'blue solid fill', pattern: /\bbg-blue-700\b/ },
  { description: 'blue solid hover', pattern: /\bbg-blue-800\b/ },
  {
    description: 'blue accent utility',
    pattern: /\b(?:text|border|border-l|outline)-blue-(?:700|800)\b/,
  },
  {
    description: 'emerald text palette',
    pattern: /\btext-emerald-(?:600|700)\b/,
  },
  {
    description: 'solid cobalt with white text (use bg-cobalt-fill)',
    pattern: /\bbg-cobalt(?![-\w])[^"'\n]*\btext-white\b/,
  },
  {
    description: 'solid crimson with white text (use bg-crimson-fill)',
    pattern: /\bbg-crimson(?![-\w])[^"'\n]*\btext-white\b/,
  },
  {
    description:
      'solid amber-save with white text needs a dark contrast override (dark:text-canvas)',
    pattern: /(?=.*\bbg-amber-save(?![-\w]))(?=.*\btext-white\b)/,
    unless: /\bdark:text-canvas\b/,
  },
  {
    description: 'light-only elevation shadow needs a dark:shadow override',
    pattern: /\bshadow-\[0_1px_2px_rgba\(17,19,24,/,
    unless: /\bdark:shadow-\[/,
  },
]

function sourceFor(file: string): string {
  if (!fs || !nodeProcess) {
    throw new Error('node:fs is unavailable; cannot audit component sources')
  }
  return fs.readFileSync(`${srcRoot}/${file}`, 'utf8')
}

function violationsFor(file: string): string[] {
  const lines = sourceFor(file).split('\n')
  return lines.flatMap((line, index) =>
    forbiddenColorRules.flatMap(({ description, pattern, unless }) =>
      pattern.test(line) && !unless?.test(line)
        ? [`src/${file}:${index + 1} — ${description}: ${line.trim()}`]
        : [],
    ),
  )
}

describe('dark mode audit: coverage', () => {
  it('discovers every production .tsx file under src', () => {
    expect(productionFiles.length).toBeGreaterThan(0)
    expect(productionFiles).toEqual(
      expect.arrayContaining([...requiredProductionFiles]),
    )
    expect(productionFiles.some((file) => file.endsWith('.test.tsx'))).toBe(
      false,
    )
  })
})

describe('dark mode audit: production components', () => {
  for (const file of productionFiles) {
    it(`${file} uses only dark-aware semantic color tokens`, () => {
      const violations = violationsFor(file)
      expect(
        violations,
        `Light-only color regressions in ${file}:\n${violations.join('\n')}`,
      ).toEqual([])
    })
  }
})
