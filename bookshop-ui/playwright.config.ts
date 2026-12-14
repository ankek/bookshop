import { defineConfig, devices } from '@playwright/test';

import { join } from 'node:path';

import {
  BASE_URL,
  DATA_DIR,
  IMPORT_ROOT,
  LIBRARY_ROOT,
  PORT,
  STORAGE_STATE,
  STUB_PORT,
  STUB_URL,
  prepareWorkspace,
} from './e2e/support/env';

/**
 * End-to-end configuration.
 *
 * The suite drives the real binary — the Go server with the compiled client
 * embedded in it — against a real PostgreSQL and a real folder of real EPUB,
 * PDF, and CBZ files. The only stand-in is the metadata providers: Open Library
 * and Google Books are replaced by a loopback fixture server (research R-17), so
 * the suite never dials the internet. `scripts/e2e.sh` builds that binary
 * and points E2E_BINARY and E2E_DATABASE_URL at it.
 *
 * Two rules follow from the suite sharing one database:
 *
 *   - It runs serially, in file order. First-run setup happens once, and the
 *     scan must precede the assertions about what it produced, so the specs
 *     are numbered and `workers` is 1.
 *   - There are no retries. A retry would re-run a mutating spec against the
 *     state its first attempt left behind, turning a real ordering bug into an
 *     intermittent pass.
 */
const binary = process.env['E2E_BINARY'];
const databaseURL = process.env['E2E_DATABASE_URL'];

if (!binary || !databaseURL) {
  throw new Error('E2E_BINARY and E2E_DATABASE_URL are required — run scripts/e2e.sh');
}

prepareWorkspace();

export default defineConfig({
  testDir: './e2e',
  workers: 1,
  fullyParallel: false,
  retries: 0,
  forbidOnly: !!process.env['CI'],
  reporter: process.env['CI'] ? [['github'], ['html', { open: 'never' }]] : [['list']],

  use: {
    baseURL: BASE_URL,
    trace: 'retain-on-failure',
    screenshot: 'only-on-failure',
  },

  projects: [
    {
      name: 'first-run',
      testMatch: /.*\.setup\.ts/,
      use: { ...devices['Desktop Chrome'] },
    },
    {
      name: 'chromium',
      testMatch: /.*\.spec\.ts/,
      dependencies: ['first-run'],
      use: { ...devices['Desktop Chrome'], storageState: STORAGE_STATE },
    },
  ],

  webServer: [
    {
      // The provider stub first: the binary reads its base URLs at startup.
      command: `node e2e/support/provider-stub.ts ${STUB_PORT} ${join(__dirname, 'e2e', 'support', 'provider-fixtures')}`,
      url: `${STUB_URL}/__health`,
      reuseExistingServer: false,
      stdout: 'pipe',
      stderr: 'pipe',
    },
    {
      command: binary,
      url: `${BASE_URL}/api/v1/healthcheck`,
      // Always a fresh process against a fresh database: the suite starts from an
      // installation that has never been set up.
      reuseExistingServer: false,
      stdout: 'pipe',
      stderr: 'pipe',
      env: {
        SERVER_ADDR: `127.0.0.1:${PORT}`,
        DATABASE_URL: databaseURL,
        LIBRARY_ROOT,
        IMPORT_DIR: IMPORT_ROOT,
        DATA_DIR,
        LOG_FORMAT: 'text',
        LOG_LEVEL: 'info',
        OPENLIBRARY_BASE_URL: STUB_URL,
        OPENLIBRARY_COVERS_BASE_URL: STUB_URL,
        GOOGLEBOOKS_BASE_URL: STUB_URL,
      },
    },
  ],
});
