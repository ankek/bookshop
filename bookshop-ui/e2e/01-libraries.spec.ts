import { expect, test } from '@playwright/test';

import { LIBRARY_NAME } from './support/env';
import { COMICS, EXPECTED_BOOK_COUNT, EXPECTED_FILE_COUNT, FICTION } from './support/library';

/**
 * Libraries, then the scan that fills them.
 *
 * Numbered first because everything after it asserts on what this scan
 * produced. The suite runs serially against one database (see
 * playwright.config.ts), so file order is the dependency order.
 */
test.describe('Libraries', () => {
  test('the folder picker browses the content root in relative terms', async ({ page }) => {
    await page.goto('/libraries/new');
    await page.getByRole('button', { name: 'Browse…' }).click();

    const picker = page.getByRole('dialog', { name: 'Choose a folder' });
    await expect(picker).toBeVisible();

    // The root serializes as "." on the wire and is named, not printed as a
    // full stop (§12.10).
    await expect(picker.getByRole('heading')).toHaveText('Library root');
    await expect(picker.getByRole('button', { name: COMICS, exact: true })).toBeVisible();

    await picker.getByRole('button', { name: FICTION, exact: true }).click();
    await expect(picker.getByRole('heading')).toHaveText(FICTION);

    // The picker offers no way out of the content root: at the root the "up
    // one level" entry is absent entirely, rather than walking the host disk.
    await picker.getByRole('button', { name: 'up one level' }).click();
    await expect(picker.getByRole('heading')).toHaveText('Library root');
    await expect(picker.getByRole('button', { name: 'up one level' })).toHaveCount(0);

    await picker.getByRole('button', { name: 'Close' }).click();
    await expect(picker).toBeHidden();
  });

  test('creates a library over the whole content root', async ({ page }) => {
    await page.goto('/libraries/new');

    await page.getByLabel('Name').fill(LIBRARY_NAME);
    await expect(page.locator('.path-row input')).toHaveValue('.');

    // The form pre-selects EPUB, PDF and CBX; FB2 and MOBI are opt-in.
    await page.getByLabel('FB2', { exact: true }).check();
    await page.getByLabel('MOBI', { exact: true }).check();

    await page.getByRole('button', { name: 'Create library' }).click();

    await expect(page).toHaveURL(/\/libraries$/);
    await expect(page.getByRole('heading', { name: LIBRARY_NAME })).toBeVisible();
    await expect(page.getByText('Reachable')).toBeVisible();
    await expect(page.getByText('Books: 0', { exact: true })).toBeVisible();
  });

  test('scans it and reports what it found', async ({ page }) => {
    await page.goto('/libraries');

    await page.getByRole('button', { name: 'Scan now' }).click();

    // Eight files on disk collapse into seven books: Dune.epub and dune.pdf are
    // one work in two formats, matched case-insensitively.
    await expect(page.getByText(`Scanned ${EXPECTED_FILE_COUNT} files`)).toBeVisible({
      timeout: 60_000,
    });
    await expect(page.getByText(`Books: ${EXPECTED_BOOK_COUNT}`, { exact: true })).toBeVisible();
    await expect(page.getByText(`Files: ${EXPECTED_FILE_COUNT}`, { exact: true })).toBeVisible();
  });

  test('records the scan as a task that can be inspected afterwards', async ({ page }) => {
    await page.goto('/tasks');

    const row = page.getByRole('row').filter({ hasText: 'Library scan' });
    await expect(row).toHaveCount(1);
    await expect(row).toContainText('completed');
    await expect(row).toContainText(`${EXPECTED_FILE_COUNT} of ${EXPECTED_FILE_COUNT} files`);
  });
});
