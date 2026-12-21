import tailwindcss from '@tailwindcss/vite'
import react from '@vitejs/plugin-react'
import type { Plugin } from 'vite'
import { defineConfig } from 'vitest/config'

interface NodeCryptoLike {
  createHash(algorithm: string): {
    update(data: string): { digest(encoding: 'hex'): string }
  }
}

interface NodeFsLike {
  existsSync(path: string): boolean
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
    throw new Error('Node builtin modules (crypto, fs, path) are required to build precache manifest')
  }
  return { crypto, fs, path, cwd: nodeProcess.cwd() }
}

function precacheManifestPlugin(): Plugin {
  let manifestVersion = ''
  let outDir = ''

  return {
    name: 'edition-precache-manifest',
    apply: 'build',
    configResolved(config) {
      const { path } = getNodeBuiltins()
      outDir = path.resolve(config.root, config.build.outDir)
    },
    generateBundle(_options, bundle) {
      const { crypto } = getNodeBuiltins()
      const assets = Object.keys(bundle)
        .filter((fileName) => fileName.endsWith('.js') || fileName.endsWith('.css'))
        .sort()
        .map((fileName) => `/${fileName}`)

      const joined = assets.join('|')
      manifestVersion = crypto.createHash('sha256').update(joined).digest('hex')

      this.emitFile({
        type: 'asset',
        fileName: 'precache-manifest.json',
        source: JSON.stringify(
          {
            version: joined,
            assets,
          },
          null,
          2,
        ),
      })
    },
    closeBundle() {
      if (!manifestVersion) return
      const { fs, path, cwd } = getNodeBuiltins()
      const swPath = path.resolve(outDir || path.resolve(cwd, 'dist'), 'sw.js')
      if (!fs.existsSync(swPath)) return
      fs.appendFileSync(swPath, `\n// precache-manifest-version: ${manifestVersion}\n`, 'utf8')
    },
  }
}

export default defineConfig({
  plugins: [react(), tailwindcss(), precacheManifestPlugin()],
  server: {
    fs: {
      allow: ['..'],
    },
    proxy: {
      '/api': 'http://127.0.0.1:8080',
      '/share': 'http://127.0.0.1:8080',
    },
  },
  test: {
    environment: 'jsdom',
    setupFiles: ['./src/test/setup.ts'],
  },
})
