import { existsSync, mkdirSync } from 'node:fs';
import { join } from 'node:path';

import { FICTION, writeLibrary } from './library';

/** Everything the run needs to agree on, in one place. */
export const PORT = Number(process.env['E2E_PORT'] ?? 6070);
export const BASE_URL = `http://127.0.0.1:${PORT}`;

/** The fixture-backed provider stub (research R-17); loopback only. */
export const STUB_PORT = Number(process.env['E2E_STUB_PORT'] ?? 6071);
export const STUB_URL = `http://127.0.0.1:${STUB_PORT}`;

export const ADMIN = { username: 'admin', password: 'correct horse battery' };
export const LIBRARY_NAME = 'Home library';
export const READER = { username: 'reader', password: 'a quiet afternoon' };

// Working directories, kept inside the project so a failed run can be read.
//
// `__dirname` rather than `import.meta.dirname`: Playwright transpiles the
// config and its imports to CommonJS, and `import.meta` is a syntax error
// there. The package is not an ES module, so this is the form that works in
// both the config and the workers.
const TMP = join(__dirname, '..', '.tmp');
export const LIBRARY_ROOT = join(TMP, 'library');
export const IMPORT_ROOT = join(TMP, 'import');
export const DATA_DIR = join(TMP, 'data');
export const STORAGE_STATE = join(TMP, 'admin.json');

/**
 * Builds the working tree, if it is not already there.
 *
 * This runs while the Playwright config is being evaluated rather than in
 * `globalSetup`, because the server validates its content roots at startup and
 * refuses to boot when one is missing — and `webServer` may start before
 * global setup does. A missing root is exactly the mass-delete scenario the
 * scan guard exists to prevent, so failing fast there is correct; the fixture
 * simply has to exist first.
 *
 * It is idempotent, and deletes nothing, because every worker process
 * re-evaluates the config: wiping here would delete the saved administrator
 * session between the first-run project and the one that depends on it.
 * Clearing the workspace belongs to `scripts/e2e.sh`, which runs once.
 */
export function prepareWorkspace(): void {
  for (const dir of [LIBRARY_ROOT, IMPORT_ROOT, DATA_DIR]) {
    mkdirSync(dir, { recursive: true });
  }
  if (!existsSync(join(LIBRARY_ROOT, FICTION))) {
    writeLibrary(LIBRARY_ROOT);
  }
}
