import { defineConfig, type Plugin } from 'vite'

interface NodeCryptoLike {
  createHash(algorithm: string): {
    update(data: string): { digest(encoding: 'hex'): string }
  }
}

interface NodeFsLike {
  existsSync(path: string): boolean
  readFileSync(path: string, encoding: 'utf8'): string
  appendFileSync(path: string, data: string, encoding: 'utf8'): void
}

interface NodePathLike {
  resolve(...paths: string[]): string
}

interface NodeProcessLike {
  cwd(): string
  getBuiltinModule?(id: 'node:crypto'): NodeCryptoLike | undefined
  getBuiltinModule?(id: 'node:fs'): NodeFsLike | undefined
  getBuiltinModule?(id: 'node:path'): NodePathLike | undefined
}

function getNodeBuiltins(): {
  crypto: NodeCryptoLike
  fs: NodeFsLike
  path: NodePathLike
  cwd: string
} {
  const nodeProcess = (globalThis as { process?: NodeProcessLike }).process
  const crypto = nodeProcess?.getBuiltinModule?.('node:crypto')
  const fs = nodeProcess?.getBuiltinModule?.('node:fs')
  const path = nodeProcess?.getBuiltinModule?.('node:path')
  if (!nodeProcess || !crypto || !fs || !path) {
    throw new Error(
      'Node builtin modules (crypto, fs, path) are required to stamp sw.js',
    )
  }
  return { crypto, fs, path, cwd: nodeProcess.cwd() }
}

function stampPrecacheManifestVersionPlugin(): Plugin {
  let outDir = ''

  return {
    name: 'edition-sw-precache-version',
    apply: 'build',
    configResolved(config) {
      const { path } = getNodeBuiltins()
      outDir = path.resolve(config.root, config.build.outDir)
    },
    closeBundle() {
      const { crypto, fs, path, cwd } = getNodeBuiltins()
      const targetOutDir = outDir || path.resolve(cwd, 'dist')
      const manifestPath = path.resolve(targetOutDir, 'precache-manifest.json')
      const swPath = path.resolve(targetOutDir, 'sw.js')
      if (!fs.existsSync(manifestPath) || !fs.existsSync(swPath)) return

      const manifest = JSON.parse(fs.readFileSync(manifestPath, 'utf8')) as {
        assets?: unknown
      } | null
      if (!manifest || !Array.isArray(manifest.assets)) return

      const joined = manifest.assets.join('|')
      const manifestVersion = crypto.createHash('sha256').update(joined).digest('hex')
      fs.appendFileSync(
        swPath,
        `\n// precache-manifest-version: ${manifestVersion}\n`,
        'utf8',
      )
    },
  }
}

export default defineConfig({
  publicDir: false,
  plugins: [stampPrecacheManifestVersionPlugin()],
  build: {
    outDir: 'dist',
    emptyOutDir: false,
    minify: false,
    rollupOptions: {
      input: 'src/sw.ts',
      output: {
        format: 'iife',
        inlineDynamicImports: true,
        entryFileNames: 'sw.js',
      },
    },
  },
})
