/// <reference types="vitest/config" />
import { defineConfig } from 'vite'
import react from '@vitejs/plugin-react'

// Dev proxy target: the Brain-safe server. The proxy rewrites Host to the
// target (each server answers its own origin only, H-2). The evaluator UI is
// exercised through scripts/dev.sh, on the evaluator's own host, so this dev
// server never carries an evaluator session.
const api = process.env.ODYS_API ?? 'http://127.0.0.1:8740'

// stripCredentials removes every credential header from an incoming /api
// request before Vite's proxy middleware sees it (a configureServer hook
// that returns nothing runs before the internal middlewares), so no path
// through http-proxy (Expect: 100-continue included) can forward one. The
// proxyReq hook below is the second line of defence (H-2 B-4).
const CREDENTIAL_HEADERS = ['cookie', 'authorization', 'proxy-authorization']
function stripCredentials() {
  return {
    name: 'odys-strip-credentials',
    configureServer(server: { middlewares: { use: (fn: (req: { url?: string; headers: Record<string, unknown> }, res: unknown, next: () => void) => void) => void } }) {
      server.middlewares.use((req, _res, next) => {
        if (req.url?.startsWith('/api')) for (const h of CREDENTIAL_HEADERS) delete req.headers[h]
        next()
      })
    },
  }
}

export default defineConfig({
  plugins: [stripCredentials(), react()],
  server: {
    host: '127.0.0.1',
    port: 5180,
    strictPort: true,
    // no CORS reflection: a foreign origin gets no Access-Control-Allow-Origin
    cors: false,
    proxy: {
      '/api': {
        target: api,
        changeOrigin: true,
        // never forward a credential: the Brain-safe server refuses evaluator
        // session cookies and Authorization, and no credential belongs on this
        // path (H-2)
        configure: (proxy) => {
          proxy.on('proxyReq', (req) => {
            for (const h of CREDENTIAL_HEADERS) req.removeHeader(h)
          })
        },
      },
    },
  },
  // assetsInlineLimit 0: never inline assets as data: URIs (the CSP allows font-src 'self' only)
  build: { outDir: 'dist', sourcemap: false, target: 'es2022', chunkSizeWarningLimit: 600, assetsInlineLimit: 0 },
  // the test files run in parallel, one forked worker per CPU less one (vitest's forks pool), each file isolated
  test: { environment: 'jsdom', include: ['src/**/*.test.{ts,tsx}'], setupFiles: ['src/test/setup.ts'], css: false, pool: 'forks', fileParallelism: true },
})
