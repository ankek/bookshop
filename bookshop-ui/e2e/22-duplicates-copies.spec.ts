import { mkdirSync, rmSync, writeFileSync } from 'node:fs';
import { join } from 'node:path';

import { expect, test } from '@playwright/test';

import {
  CATALOG,
  api,
  apiToken,
  axe,
  createLibrary,
  createUser,
  deleteLibrary,
  fill,
  libraryCard,
  libraryIdOf,
  signIn,
} from './support/duplicates';
import { BASE_URL, LIBRARY_ROOT, STORAGE_STATE } from './support/env';
import { minimalEpub } from './support/zip';

/**
 * Other copies of a kept book (feature 006, US7; FR-041, FR-042, NFR-011).
 *
 * One library over its own folder holding two synthetic EPUBs with the same
 * ISBN-13 and title. The pair is hidden through the API (the review page has
 * its own spec, 21), leaving one keeper with one hidden copy:
 *   - the "1 other copy" badge shows in the grid, in the list and on the detail
 *     page (text, never colour alone), and the detail page passes axe;
 *   - a plain user with CAN_DOWNLOAD sees the Other copies panel, downloads the
 *     hidden copy through `?keeper=`, and is offered no keeper or unhide action;
 *   - the id of a hidden copy is a not-found page;
 *   - a manager makes the hidden copy the kept one: the page moves to the new
 *     keeper, and the former keeper's id becomes a not-found page.
 */
const T = CATALOG.en;
const LIB = 'Dup copies en';
const FOLDER = 'duplicates-e2e/copies-en';
const TITLE = 'Gamma Tale en';
const ISBN = '9781861972712';
const READER = { username: 'copyreader', password: 'may only download' };

test.describe('Other copies', () => {
  test.describe.configure({ mode: 'serial' });

  let libraryId = 0;
  let keeperId = 0;
  let copyId = 0;
  let copyFileName = '';

  test.beforeAll(() => {
    const dir = join(LIBRARY_ROOT, FOLDER);
    mkdirSync(dir, { recursive: true });
    writeFileSync(join(dir, 'gamma-one.epub'), minimalEpub(TITLE, 'Gus Author', ISBN));
    writeFileSync(join(dir, 'gamma-two.epub'), minimalEpub(TITLE, 'Gus Author', ISBN));
  });

  test.afterAll(async ({ browser }) => {
    const context = await browser.newContext({ baseURL: BASE_URL, storageState: STORAGE_STATE });
    const page = await context.newPage();
    try {
      await deleteLibrary(page, LIB);
    } finally {
      await context.close();
      rmSync(join(LIBRARY_ROOT, FOLDER), { recursive: true, force: true });
    }
  });

  test('creates the library, scans it, and hides the extra copy', async ({ page }) => {
    test.setTimeout(150_000);
    await createLibrary(page, T, LIB, FOLDER);
    await libraryCard(page, LIB)
      .getByRole('button', { name: T['admin.libraries.scanNow'] })
      .click();

    await expect(async () => {
      await page.goto('/libraries');
      await expect(libraryCard(page, LIB).getByTestId('duplicates-health-count')).toHaveText(
        T['duplicates.health.summaryOne'],
        { timeout: 3_000 },
      );
    }).toPass({ timeout: 90_000, intervals: [1_000, 2_000, 3_000] });

    libraryId = await libraryIdOf(page, T, LIB);

    // Hide through the API: the review page is exercised by spec 21.
    const token = await apiToken();
    const list = await api(token, `/libraries/${libraryId}/duplicates?view=candidates`);
    expect(list.status).toBe(200);
    const groups = (
      list.body as {
        items: { suggestedKeeperId: number; members: { bookId: number }[] }[];
      }
    ).items;
    expect(groups).toHaveLength(1);
    keeperId = groups[0].suggestedKeeperId;
    const others = groups[0].members.map((m) => m.bookId).filter((id) => id !== keeperId);
    expect(others).toHaveLength(1);
    copyId = others[0];

    const hide = await api(token, `/libraries/${libraryId}/duplicates/hide`, {
      method: 'POST',
      data: { groups: [{ keeperId, bookIds: others }] },
    });
    expect(hide.status, JSON.stringify(hide.body)).toBe(200);

    const copies = await api(token, `/books/${keeperId}/copies`);
    const items = (copies.body as { items: { files: { fileName: string }[] }[] }).items;
    expect(items).toHaveLength(1);
    copyFileName = items[0].files[0].fileName;
  });

  test('the badge shows in the grid', async ({ page }) => {
    await page.goto(`/books?libraryId=${libraryId}`);
    const tiles = page.locator('.grid li').filter({ hasText: TITLE });
    await expect(tiles).toHaveCount(1);
    const badge = tiles.getByTestId('copies-badge');
    await expect(badge).toHaveText(T['duplicates.copies.badge.one']);
    await expect(badge).toHaveAccessibleName(fill(T['duplicates.copies.badge.label'], { n: 1 }));
    await expect(badge.locator('svg')).toHaveAttribute('aria-hidden', 'true');
  });

  test('the badge shows in the list', async ({ page }) => {
    await page.goto(`/books?libraryId=${libraryId}`);
    await page.getByRole('button', { name: T['books.list.list'], exact: true }).click();
    const row = page.getByTestId(`row-${keeperId}`);
    await expect(row).toBeVisible();
    await expect(row.getByTestId('copies-badge')).toHaveText(T['duplicates.copies.badge.one']);
    await expect(page.locator('tbody tr')).toHaveCount(1);
  });

  test('the detail page shows the badge and the Other copies panel, and passes axe', async ({
    page,
  }) => {
    await page.goto(`/books/${keeperId}`);
    await expect(page.getByRole('heading', { name: TITLE, level: 1 })).toBeVisible();
    await expect(page.getByTestId('copies-badge')).toHaveText(T['duplicates.copies.badge.one']);

    await expect(page.getByRole('heading', { name: T['duplicates.copies.title'] })).toBeVisible();
    const table = page.getByTestId('other-copies');
    await expect(table.locator('tbody tr')).toHaveCount(1);
    await expect(page.getByTestId(`copy-${copyId}`)).toContainText('EPUB');
    // The administrator holds every capability: all three actions are offered.
    await expect(page.getByTestId('copy-download')).toBeVisible();
    await expect(page.getByTestId('copy-make-keeper')).toBeVisible();
    await expect(page.getByTestId('copy-unhide')).toBeVisible();

    expect(await axe(page), 'axe on the detail page with Other copies').toEqual([]);
  });

  test('a plain user downloads the hidden copy through the keeper and manages nothing', async ({
    page,
    browser,
  }) => {
    test.setTimeout(90_000);
    await createUser(page, READER, LIB, [T['app.permission.CAN_DOWNLOAD']]);

    const context = await browser.newContext({
      baseURL: BASE_URL,
      storageState: { cookies: [], origins: [] },
    });
    const plain = await context.newPage();
    try {
      await signIn(plain, READER);
      await plain.goto(`/books/${keeperId}`);
      await expect(plain.getByRole('heading', { name: TITLE, level: 1 })).toBeVisible();
      await expect(plain.getByTestId('copies-badge')).toBeVisible();

      await expect(plain.getByTestId('other-copies')).toBeVisible();
      await expect(plain.getByTestId('copy-make-keeper')).toHaveCount(0);
      await expect(plain.getByTestId('copy-unhide')).toHaveCount(0);

      const button = plain.getByTestId('copy-download');
      await expect(button).toHaveAccessibleName(
        fill(T['duplicates.copies.download.label'], { title: TITLE, format: 'EPUB' }),
      );
      const response = plain.waitForResponse((r) =>
        new RegExp(`/api/v1/books/${copyId}/files/\\d+/download\\?keeper=${keeperId}$`).test(
          r.url(),
        ),
      );
      const download = plain.waitForEvent('download');
      await button.click();
      expect((await response).status()).toBe(200);
      expect((await download).suggestedFilename()).toBe(copyFileName);

      // Without the keeper, the server serves a hidden copy to nobody.
      const token = await apiToken(READER);
      const copy = await api(token, `/books/${keeperId}/copies`);
      const fileId = (copy.body as { items: { files: { id: number }[] }[] }).items[0].files[0].id;
      const bare = await api(token, `/books/${copyId}/files/${fileId}/download`);
      expect(bare.status).toBe(404);
    } finally {
      await context.close();
    }
  });

  test('the id of a hidden copy is not found', async ({ page }) => {
    await page.goto(`/books/${copyId}`);
    await expect(page.getByRole('alert')).toContainText('BOOK_NOT_FOUND');
    await expect(page.getByRole('heading', { name: TITLE, level: 1 })).toHaveCount(0);
  });

  test('a manager makes the hidden copy the kept one', async ({ page }) => {
    await page.goto(`/books/${keeperId}`);
    await expect(page.getByTestId(`copy-${copyId}`)).toBeVisible();

    await page.getByTestId('copy-make-keeper').click();
    const dialog = page.getByTestId('copies-confirm');
    await expect(dialog).toBeVisible();
    await expect(page.getByTestId('copies-confirm-cancel')).toBeFocused();
    expect(await axe(page), 'axe with the keeper confirm dialog open').toEqual([]);

    await page.getByTestId('copies-confirm-ok').click();

    // The page follows the book that is now visible; the old one is its copy.
    await expect(page).toHaveURL(new RegExp(`/books/${copyId}$`));
    await expect(page.getByRole('heading', { name: TITLE, level: 1 })).toBeVisible();
    await expect(page.getByTestId('copies-badge')).toHaveText(T['duplicates.copies.badge.one']);
    await expect(page.getByTestId(`copy-${keeperId}`)).toBeVisible();

    // The former keeper is hidden now: not found.
    await page.goto(`/books/${keeperId}`);
    await expect(page.getByRole('alert')).toContainText('BOOK_NOT_FOUND');

    // And the grid shows the new keeper only.
    await page.goto(`/books?libraryId=${libraryId}`);
    await expect(page.locator('.grid .title').filter({ hasText: TITLE })).toHaveCount(1);
    await expect(page.locator(`a[href="/books/${copyId}"]`)).toHaveCount(1);
    await expect(page.locator(`a[href="/books/${keeperId}"]`)).toHaveCount(0);
  });

  test('unhide from the panel returns the copy to the library', async ({ page }) => {
    await page.goto(`/books/${copyId}`);
    await page.getByTestId('copy-unhide').click();
    await expect(page.getByTestId('copies-confirm')).toBeVisible();
    await page.getByTestId('copies-confirm-ok').click();
    await expect(page.getByTestId('copies-badge')).toHaveCount(0);

    await page.goto(`/books?libraryId=${libraryId}`);
    await expect(page.locator('.grid .title').filter({ hasText: TITLE })).toHaveCount(2);
  });
});
