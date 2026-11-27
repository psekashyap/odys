import { defineConfig, devices } from '@playwright/test'
import fs from 'node:fs'
import os from 'node:os'
import path from 'node:path'

// Artifacts (traces, screenshots, videos, perf JSON) are written outside the
// repository, into a directory private to this run: ODYS_E2E_OUT when set
// (the gate sets it inside its private directory), else a fresh mkdtemp
// directory, exported so the workers and env.ts write into the same one.
// Never a predictable shared path (review F2).
if (!process.env.ODYS_E2E_OUT) process.env.ODYS_E2E_OUT = fs.mkdtempSync(path.join(os.tmpdir(), 'odys-e2e-out-'))
const out = process.env.ODYS_E2E_OUT

export default defineConfig({
  testDir: './e2e',
  outputDir: path.join(out, 'results'),
  fullyParallel: false,
  workers: 1,
  retries: 0,
  timeout: 60_000,
  expect: { timeout: 10_000 },
  reporter: [['list'], ['json', { outputFile: path.join(out, 'report.json') }]],
  globalSetup: './e2e/global-setup.ts', // returns its own teardown: the servers it started are killed by handle
  use: {
    trace: 'on',
    screenshot: 'on',
    video: 'off',
    launchOptions: process.env.ODYS_CHROMIUM ? { executablePath: process.env.ODYS_CHROMIUM } : {},
  },
  projects: [
    { name: 'desktop', use: { ...devices['Desktop Chrome'], viewport: { width: 1440, height: 900 } }, testIgnore: /responsive/ },
    { name: 'responsive', use: { ...devices['Desktop Chrome'] }, testMatch: /responsive/ },
  ],
})
