import tailwindcss from '@tailwindcss/vite'
import react from '@vitejs/plugin-react'
import type { Plugin } from 'vite'
import { defineConfig } from 'vitest/config'

function precacheManifestPlugin(): Plugin {
  return {
    name: 'edition-precache-manifest',
    apply: 'build',
    generateBundle(_options, bundle) {
      const assets = Object.keys(bundle)
        .filter((fileName) => fileName.endsWith('.js') || fileName.endsWith('.css'))
        .sort()
        .map((fileName) => `/${fileName}`)

      const joined = assets.join('|')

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
