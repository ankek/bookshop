import { mkdirSync, rmSync, writeFileSync } from 'node:fs';
import { join } from 'node:path';

import { type Page, expect, test } from '@playwright/test';

import { BASE_URL, LIBRARY_ROOT, STORAGE_STATE } from './support/env';
import {
  CATALOG,
  type Locale,
  api,
  apiToken,
  axe,
  createLibrary,
  createUser,
  deleteLibrary,
  fill,
  libraryCard,
  setLocale,
  signIn,
  tabTo,
} from './support/duplicates';
import { minimalEpub } from './support/zip';

/**
 * Duplicate review (feature 006, US7; FR-040, FR-041, FR-043, NFR-011, SC-007),
 * in English and in German.
 *
 * Per locale, one library over its own folder of synthetic EPUBs (research
 * R-17):
 *   - "Alpha": two files, same ISBN-13 and title             -> HIGH group
 *   - "Bravo": two files, same title and authors, no ISBN    -> HIGH group
 *   - "Low One" / "Low Two": same ISBN, different titles     -> LOW group
 *
 * The path: the health row on the Libraries page -> Review -> the Duplicates
 * page -> "Select all high-confidence" (the LOW group stays unselected) -> the
 * confirm dialog states the counts -> hide -> the Hidden tab -> unhide one ->
 * the grid shows it again. A keyboard-only run repeats the hide without the
 * mouse, and a user without CAN_MANAGE_LIBRARY finds no link and is refused.
 * Axe (WCAG 2 A/AA) runs on the page and on the open dialog.
 */
const PLAIN_PASSWORD = 'nothing to manage here';

for (const locale of ['en', 'de'] as const satisfies readonly Locale[]) {
  const T = CATALOG[locale];
  const LIB = `Dup review ${locale}`;
  const FOLDER = `duplicates-e2e/review-${locale}`;
  const PLAIN = { username: `dupplain-${locale}`, password: PLAIN_PASSWORD };

  const ALPHA = `Alpha Tale ${locale}`;
  const BRAVO = `Bravo Tale ${locale}`;
  const LOW1 = `Low One ${locale}`;
  const LOW2 = `Low Two ${locale}`;
  const ISBN_ALPHA = '9780306406157';
  const ISBN_LOW = '9783161484100';

  test.describe(`Duplicate review (${locale})`, () => {
    test.describe.configure({ mode: 'serial' });

    let libraryId = 0;

    test.beforeAll(() => {
      const dir = join(LIBRARY_ROOT, FOLDER);
      mkdirSync(dir, { recursive: true });
      const put = (file: string, title: string, author: string, isbn?: string) =>
        writeFileSync(join(dir, file), minimalEpub(title, author, isbn));
      put('alpha-one.epub', ALPHA, 'Ada Author', ISBN_ALPHA);
      put('alpha-two.epub', ALPHA, 'Ada Author', ISBN_ALPHA);
      put('bravo-one.epub', BRAVO, 'Ben Author');
      put('bravo-two.epub', BRAVO, 'Ben Author');
      put('low-one.epub', LOW1, 'Lee Author', ISBN_LOW);
      put('low-two.epub', LOW2, 'Lee Author', ISBN_LOW);
    });

    test.afterAll(async ({ browser }) => {
      // A fresh context is English, whatever locale the tests used.
      const context = await browser.newContext({ baseURL: BASE_URL, storageState: STORAGE_STATE });
      const page = await context.newPage();
      try {
        await deleteLibrary(page, LIB);
      } finally {
        await context.close();
        rmSync(join(LIBRARY_ROOT, FOLDER), { recursive: true, force: true });
      }
    });

    const groupCards = (page: Page) => page.locator('article[data-testid^="group-"]');
    const groupByConfidence = (page: Page, confidence: 'HIGH' | 'LOW') =>
      groupCards(page).filter({ hasText: T[`duplicates.confidence.${confidence}`] });
    const tab = (page: Page, view: 'candidates' | 'hidden' | 'dismissed') =>
      page.getByTestId(`tab-${view}`);
    const tabLabel = (view: 'candidates' | 'hidden', count: number) =>
      fill(T[`duplicates.tab.${view}`], { count });

    /** Titles shown in the library's grid, via the library filter in the URL. */
    async function gridCount(page: Page, title: string): Promise<number> {
      await page.goto(`/books?libraryId=${libraryId}`);
      await expect(page.getByRole('heading', { level: 1 }).first()).toBeVisible();
      return page.locator('.grid .title').filter({ hasText: title }).count();
    }

    async function openDuplicates(page: Page): Promise<void> {
      await page.goto(`/libraries/${libraryId}/duplicates`);
      await expect(
        page.getByRole('heading', { name: T['duplicates.title'], level: 1 }),
      ).toBeVisible();
    }

    test('creates the library, scans it, and the health row counts three groups', async ({
      page,
    }) => {
      test.setTimeout(150_000);
      await setLocale(page, locale);
      await createLibrary(page, T, LIB, FOLDER);

      await libraryCard(page, LIB)
        .getByRole('button', { name: T['admin.libraries.scanNow'] })
        .click();

      await expect(async () => {
        await page.goto('/libraries');
        await expect(libraryCard(page, LIB).getByTestId('duplicates-health-count')).toHaveText(
          fill(T['duplicates.health.summary'], { count: 3 }),
          { timeout: 3_000 },
        );
      }).toPass({ timeout: 90_000, intervals: [1_000, 2_000, 3_000] });

      const href = await libraryCard(page, LIB)
        .getByTestId('duplicates-health-review')
        .getAttribute('href');
      libraryId = Number(/\/libraries\/(\d+)\/duplicates/.exec(href ?? '')?.[1]);
      expect(libraryId).toBeGreaterThan(0);

      // Six files, six visible books until something is hidden.
      await page.goto(`/books?libraryId=${libraryId}`);
      await expect(page.locator('.grid .title')).toHaveCount(6, { timeout: 30_000 });
    });

    test('health link opens the Duplicates page, which passes axe', async ({ page }) => {
      await setLocale(page, locale);
      await page.goto('/libraries');
      const review = libraryCard(page, LIB).getByTestId('duplicates-health-review');
      await expect(review).toHaveAccessibleName(
        fill(T['duplicates.health.reviewLabel'], { library: LIB }),
      );
      await review.click();
      await expect(page).toHaveURL(new RegExp(`/libraries/${libraryId}/duplicates$`));
      await expect(
        page.getByRole('heading', { name: T['duplicates.title'], level: 1 }),
      ).toBeVisible();

      await expect(tab(page, 'candidates')).toHaveText(tabLabel('candidates', 3));
      await expect(tab(page, 'hidden')).toHaveText(tabLabel('hidden', 0));
      await expect(groupCards(page)).toHaveCount(3);
      await expect(groupByConfidence(page, 'HIGH')).toHaveCount(2);
      await expect(groupByConfidence(page, 'LOW')).toHaveCount(1);
      // Reasons are translated, not raw codes.
      await expect(page.getByText(T['duplicates.reason.ISBN13']).first()).toBeVisible();
      await expect(page.getByText(T['duplicates.reason.TITLE_AUTHORS']).first()).toBeVisible();

      expect(await axe(page), `axe (${locale}) on the Duplicates page`).toEqual([]);
    });

    test('selects every high-confidence group, confirms with the count, and hides', async ({
      page,
    }) => {
      await setLocale(page, locale);
      await openDuplicates(page);
      await expect(groupCards(page)).toHaveCount(3);

      // Nothing is pre-selected.
      await expect(page.getByTestId('bulk-bar')).toHaveCount(0);

      await page.getByTestId('select-high').click();
      const high = groupByConfidence(page, 'HIGH');
      const low = groupByConfidence(page, 'LOW');
      await expect(high.locator('input.pick').first()).toBeChecked();
      await expect(high.locator('input.pick').last()).toBeChecked();
      await expect(low.locator('input.pick')).not.toBeChecked();
      await expect(page.getByTestId('bulk-count')).toHaveText(
        fill(T['duplicates.bulk.selected'], {
          groups: fill(T['duplicates.groups.other'], { n: 2 }),
        }),
      );

      await page.getByTestId('bulk-hide').click();
      const dialog = page.getByTestId('confirm-dialog');
      await expect(dialog).toBeVisible();
      // The dialog states the number of books before anything is sent.
      await expect(page.getByTestId('confirm-title')).toHaveText(
        fill(T['duplicates.confirm.title'], {
          books: fill(T['duplicates.books.other'], { n: 2 }),
          groups: fill(T['duplicates.groups.other'], { n: 2 }),
        }),
      );
      await expect(page.getByTestId('confirm-list').getByRole('listitem')).toHaveCount(2);
      expect(await axe(page), `axe (${locale}) with the confirm dialog open`).toEqual([]);

      // Cancel sends nothing.
      await page.getByTestId('confirm-cancel').click();
      await expect(dialog).toHaveCount(0);
      await expect(tab(page, 'candidates')).toHaveText(tabLabel('candidates', 3));

      await page.getByTestId('bulk-hide').click();
      await page.getByTestId('confirm-submit').click();
      await expect(dialog).toHaveCount(0);
      await expect(page.getByTestId('live')).toHaveText(
        fill(T['duplicates.live.hidden'], {
          books: fill(T['duplicates.books.other'], { n: 2 }),
          groups: fill(T['duplicates.groups.other'], { n: 2 }),
        }),
      );
      // Only the LOW group is left to review.
      await expect(groupCards(page)).toHaveCount(1);
      await expect(groupByConfidence(page, 'LOW')).toHaveCount(1);
      await expect(tab(page, 'candidates')).toHaveText(tabLabel('candidates', 1));
      await expect(tab(page, 'hidden')).toHaveText(tabLabel('hidden', 2));

      // Nothing was deleted: the hidden copies are gone from the grid, the books stay.
      expect(await gridCount(page, ALPHA)).toBe(1);
      expect(await gridCount(page, BRAVO)).toBe(1);
      expect(await gridCount(page, LOW1)).toBe(1);
      expect(await gridCount(page, LOW2)).toBe(1);
    });

    test('Hidden tab: unhide one group and the copy is back in the grid', async ({ page }) => {
      await setLocale(page, locale);
      await openDuplicates(page);
      await tab(page, 'hidden').click();
      await expect(tab(page, 'hidden')).toHaveAttribute('aria-selected', 'true');
      await expect(groupCards(page)).toHaveCount(2);
      await expect(page.getByTestId('bulk-bar')).toHaveCount(0);

      const alpha = groupCards(page).filter({ hasText: ALPHA });
      await expect(alpha.getByText(T['duplicates.badge.hidden'], { exact: true })).toBeVisible();
      expect(await axe(page), `axe (${locale}) on the Hidden tab`).toEqual([]);

      await alpha.locator('[data-testid^="group-unhide-"]').click();
      await expect(page.getByTestId('live')).toHaveText(
        fill(T['duplicates.live.unhidden'], { books: T['duplicates.books.one'] }),
      );
      await expect(groupCards(page)).toHaveCount(1);
      await expect(tab(page, 'hidden')).toHaveText(tabLabel('hidden', 1));
      await expect(tab(page, 'candidates')).toHaveText(tabLabel('candidates', 2));

      // Back in the grid as its own book.
      expect(await gridCount(page, ALPHA)).toBe(2);
      expect(await gridCount(page, BRAVO)).toBe(1);
    });

    test('keyboard only: tabs, selection, and the confirm dialog work without a mouse', async ({
      page,
    }) => {
      await setLocale(page, locale);
      await openDuplicates(page);
      await expect(groupCards(page)).toHaveCount(2);

      // Tabs: reach the tablist with Tab, move with the arrow keys.
      await tabTo(page, tab(page, 'candidates'));
      await page.keyboard.press('ArrowRight');
      await expect(tab(page, 'hidden')).toBeFocused();
      await expect(tab(page, 'hidden')).toHaveAttribute('aria-selected', 'true');
      await expect(groupCards(page)).toHaveCount(1);
      await page.keyboard.press('ArrowLeft');
      await expect(tab(page, 'candidates')).toBeFocused();
      await expect(tab(page, 'candidates')).toHaveAttribute('aria-selected', 'true');
      await expect(groupCards(page)).toHaveCount(2);

      // Selection: the shortcut button, then the bulk action.
      await tabTo(page, page.getByTestId('select-high'));
      await page.keyboard.press('Enter');
      await expect(page.getByTestId('bulk-count')).toHaveText(
        fill(T['duplicates.bulk.selected'], { groups: T['duplicates.groups.one'] }),
      );
      await expect(groupByConfidence(page, 'HIGH').locator('input.pick')).toBeChecked();
      await expect(groupByConfidence(page, 'LOW').locator('input.pick')).not.toBeChecked();

      // Space toggles a group checkbox as well.
      const lowPick = groupByConfidence(page, 'LOW').locator('input.pick');
      await tabTo(page, lowPick);
      await page.keyboard.press('Space');
      await expect(lowPick).toBeChecked();
      await page.keyboard.press('Space');
      await expect(lowPick).not.toBeChecked();

      // Dialog: focus lands on Cancel, Tab stays inside, Escape closes and gives focus back.
      const bulkHide = page.getByTestId('bulk-hide');
      await tabTo(page, bulkHide);
      await page.keyboard.press('Enter');
      const dialog = page.getByTestId('confirm-dialog');
      await expect(dialog).toBeVisible();
      await expect(page.getByTestId('confirm-cancel')).toBeFocused();
      await page.keyboard.press('Tab');
      await expect(page.getByTestId('confirm-submit')).toBeFocused();
      await page.keyboard.press('Tab');
      await expect(page.getByTestId('confirm-cancel')).toBeFocused();
      await page.keyboard.press('Escape');
      await expect(dialog).toHaveCount(0);
      await expect(bulkHide).toBeFocused();

      // Enter on the opener, Tab to Hide, Enter: hidden without touching the mouse.
      await page.keyboard.press('Enter');
      await expect(dialog).toBeVisible();
      await page.keyboard.press('Tab');
      await expect(page.getByTestId('confirm-submit')).toBeFocused();
      await page.keyboard.press('Enter');
      await expect(dialog).toHaveCount(0);
      await expect(page.getByTestId('live')).toHaveText(
        fill(T['duplicates.live.hidden'], {
          books: T['duplicates.books.one'],
          groups: T['duplicates.groups.one'],
        }),
      );
      await expect(tab(page, 'hidden')).toHaveText(tabLabel('hidden', 2));
      await expect(tab(page, 'candidates')).toHaveText(tabLabel('candidates', 1));
    });

    test('Not duplicates dismisses a group and Undo brings it back', async ({ page }) => {
      await setLocale(page, locale);
      await openDuplicates(page);
      await expect(groupCards(page)).toHaveCount(1);

      await groupByConfidence(page, 'LOW').locator('[data-testid^="group-dismiss-"]').click();
      await expect(page.getByTestId('live')).toHaveText(T['duplicates.live.dismissed']);
      await expect(page.getByTestId('empty')).toHaveText(T['duplicates.empty.candidates']);

      await tab(page, 'dismissed').click();
      await expect(groupCards(page)).toHaveCount(1);
      await groupCards(page).locator('[data-testid^="group-undismiss-"]').click();
      await expect(page.getByTestId('live')).toHaveText(T['duplicates.live.undismissed']);
      await expect(page.getByTestId('empty')).toHaveText(T['duplicates.empty.dismissed']);

      await tab(page, 'candidates').click();
      await expect(groupByConfidence(page, 'LOW')).toHaveCount(1);
    });

    test('a user without CAN_MANAGE_LIBRARY sees no link and is refused', async ({
      page,
      browser,
    }) => {
      test.setTimeout(90_000);
      await createUser(page, PLAIN, LIB);

      const context = await browser.newContext({
        baseURL: BASE_URL,
        storageState: { cookies: [], origins: [] },
      });
      const plain = await context.newPage();
      try {
        await signIn(plain, PLAIN);
        await setLocale(plain, locale);

        // No door: neither the rail nor the Libraries page offers the link.
        await plain.goto('/books');
        await expect(plain.getByRole('heading', { level: 1 }).first()).toBeVisible();
        await expect(
          plain.getByRole('link', { name: T['duplicates.nav'], exact: true }),
        ).toHaveCount(0);
        await plain.goto('/libraries');
        await expect(plain).toHaveURL(/\/books$/);
        await expect(plain.getByTestId('duplicates-health-review')).toHaveCount(0);

        // The route guard turns the typed URL away ...
        await plain.goto(`/libraries/${libraryId}/duplicates`);
        await expect(plain).toHaveURL(/\/books$/);
        await expect(plain.getByTestId('tab-candidates')).toHaveCount(0);

        // ... and the server refuses the call regardless of the client.
        const token = await apiToken(PLAIN);
        const list = await api(token, `/libraries/${libraryId}/duplicates?view=candidates`);
        expect(list.status).toBe(403);
        const hide = await api(token, `/libraries/${libraryId}/duplicates/hide`, {
          method: 'POST',
          data: { groups: [{ keeperId: 1, bookIds: [2] }] },
        });
        expect(hide.status).toBe(403);
      } finally {
        await context.close();
      }
    });
  });
}
