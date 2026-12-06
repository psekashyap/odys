import { defineConfig, devices } from '@playwright/test'
import fs from 'node:fs'
import path from 'node:path'

// Manual browser security validation (npm run e2e:genuine), not part of `odys check`:
// a real browser against the GENUINE TEST-authority FACTORY_V2_EPISODE
// bundle, served by cmd/odys-eval-server's TestGenuineFactoryBundleServeForBrowser
// (the servers' handlers on 127.0.0.1 / 127.0.0.2; the binaries serve a
// SEALED_EXPORT only under a root-owned deployment). No globalSetup: nothing
// is built or started here. Every artifact (traces, screenshots, response
// bodies, DOM) carries Brain data and, on the evaluator origin, evaluator
// truth: ODYS_GENUINE_OUT must be an existing private (0700) directory
// outside any checkout, and nothing is written anywhere else.
const out = process.env.ODYS_GENUINE_OUT
if (!out || !path.isAbsolute(out) || (fs.statSync(out).mode & 0o077) !== 0) throw new Error('ODYS_GENUINE_OUT must be an absolute, existing, mode-0700 directory')
process.env.ODYS_E2E_OUT = out

export default defineConfig({
  testDir: './e2e/genuine',
  testMatch: /\.genuine\.ts$/,
  outputDir: path.join(out, 'results'),
  fullyParallel: false,
  workers: 1,
  retries: 0,
  timeout: 180_000,
  expect: { timeout: 20_000 },
  reporter: [['list'], ['json', { outputFile: path.join(out, 'report.json') }]],
  use: {
    trace: 'off',
    screenshot: 'off',
    video: 'off',
    launchOptions: process.env.ODYS_CHROMIUM ? { executablePath: process.env.ODYS_CHROMIUM } : {},
  },
  projects: [{ name: 'desktop', use: { ...devices['Desktop Chrome'], viewport: { width: 1600, height: 1000 } } }],
})
