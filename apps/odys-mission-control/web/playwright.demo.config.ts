import { defineConfig, devices } from '@playwright/test'
import fs from 'node:fs'
import os from 'node:os'
import path from 'node:path'

// Manual browser verification (npm run e2e:demo), not part of `odys check`, against servers that are already
// running (scripts/demo-replay.sh up <run-dir>), for example the integrated run's verified records. No global setup: nothing is built or started here. See e2e/demo/.
if (!process.env.ODYS_E2E_OUT) process.env.ODYS_E2E_OUT = fs.mkdtempSync(path.join(os.tmpdir(), 'odys-demo-out-'))
const out = process.env.ODYS_E2E_OUT

export default defineConfig({
  testDir: './e2e/demo',
  testMatch: /\.demo\.ts$/,
  outputDir: path.join(out, 'demo-results'),
  fullyParallel: false,
  workers: 1,
  retries: 0,
  timeout: 600_000,
  expect: { timeout: 30_000 },
  reporter: [['list'], ['json', { outputFile: path.join(out, 'demo-report.json') }]],
  use: {
    ...devices['Desktop Chrome'],
    viewport: { width: 1600, height: 1000 },
    trace: 'off',
    screenshot: 'off',
    launchOptions: process.env.ODYS_CHROMIUM ? { executablePath: process.env.ODYS_CHROMIUM } : {},
  },
})
