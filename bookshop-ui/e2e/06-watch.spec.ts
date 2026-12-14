import { rmSync } from 'node:fs';

import { expect, test } from '@playwright/test';

import { ADMIN, BASE_URL, LIBRARY_NAME, LIBRARY_ROOT, STORAGE_STATE } from './support/env';
import { EXPECTED_BOOK_COUNT, writeExtraEpub } from './support/library';

/**
 * Watch mode: a file dropped into a watched library becomes a book on a page
 * that is already open, with no reload.
 *
 * Cleanup choice: the dropped file is deleted at the end and the library's
 * watch is switched off again, so the shared state is back to what 02 asserted
 * (EXPECTED_BOOK_COUNT books). The watcher's removal of the book is awaited
 * best-effort; nothing numbered after this spec counts books.
 */
const TITLE = 'Watched Arrival';
const DROP = 'watch-drop/Watched Arrival.epub';

test.describe.configure({ mode: 'serial' });

test.describe('Watching a library', () => {
  test('enables watch and health reports the mechanism', async ({ page }) => {
    await page.goto('/libraries');
    await page.getByRole('link', { name: LIBRARY_NAME, exact: true }).click();
    await expect(page.getByRole('heading', { name: LIBRARY_NAME, level: 1 })).toBeVisible();

    await page.getByLabel('Watch this library for file changes').check();
    await page.getByRole('button', { name: /save/i }).click();
    await expect(page).toHaveURL(/\/libraries$/);

    // The chip is pushed live; it must settle on something other than Off.
    const chip = page.locator('.chip', { hasText: 'Watch:' });
    await expect(chip).toBeVisible();
    await expect(chip).not.toContainText('Off', { timeout: 15_000 });
    const label = (await chip.textContent())?.trim();
    expect(label).toMatch(/Watch: (File events|Polling)/);
    console.log(`watch mechanism seen in list chip: ${label}`);

    // The edit screen's status panel agrees.
    await page.getByRole('link', { name: LIBRARY_NAME, exact: true }).click();
    const panel = page.getByRole('region', { name: 'Watch status' });
    await expect(panel).toContainText('Watching');
    await expect(panel.locator('div', { hasText: 'Mechanism' }).first()).toContainText(
      /File events|Polling/,
    );
  });

  test('a dropped file appears as a book without a reload', async ({ page }) => {
    test.setTimeout(90_000);

    await page.goto('/books');
    await expect(page.getByText(`${EXPECTED_BOOK_COUNT} books`, { exact: true })).toBeVisible();
    await expect(page.locator('.grid .title').filter({ hasText: TITLE })).toHaveCount(0);

    // No page.reload()/goto from here on: the page stays open throughout.
    writeExtraEpub(LIBRARY_ROOT, DROP, TITLE);
    const dropped = Date.now();

    // The open Books list must show the arrival by itself (SC-2): no
    // navigation, no reload. The 10 s budget is the success criterion.
    await expect(page.locator('.grid .title').filter({ hasText: TITLE })).toHaveCount(1, {
      timeout: 10_000,
    });
    console.log(`book appeared in the open /books page after ${Date.now() - dropped} ms`);

    // The server side agrees (page's own session token).
    const token = await page.evaluate(
      async ({ u, p }) => {
        const r = await fetch('/api/v1/auth/login', {
          method: 'POST',
          headers: { 'Content-Type': 'application/json' },
          body: JSON.stringify({ username: u, password: p }),
        });
        return ((await r.json()) as { accessToken: string }).accessToken;
      },
      { u: ADMIN.username, p: ADMIN.password },
    );
    const r = await page.request.get('/api/v1/books', {
      headers: { Authorization: `Bearer ${token}` },
    });
    expect(JSON.stringify(await r.json())).toContain(TITLE);
    await expect(page.getByText(`${EXPECTED_BOOK_COUNT + 1} books`, { exact: true })).toBeVisible();
  });

  test.afterAll(async ({ browser }) => {
    rmSync(`${LIBRARY_ROOT}/watch-drop`, { recursive: true, force: true });

    const context = await browser.newContext({ baseURL: BASE_URL, storageState: STORAGE_STATE });
    const page = await context.newPage();
    try {
      // Best effort: wait for the watcher to drop the book again.
      await page.goto('/books');
      await page
        .locator('.grid .title')
        .filter({ hasText: TITLE })
        .waitFor({ state: 'detached', timeout: 15_000 })
        .catch(() => undefined);

      await page.goto('/libraries');
      await page.getByRole('link', { name: LIBRARY_NAME, exact: true }).click();
      await page.getByLabel('Watch this library for file changes').uncheck();
      await page.getByRole('button', { name: /save/i }).click();
    } finally {
      await context.close();
    }
  });
});
