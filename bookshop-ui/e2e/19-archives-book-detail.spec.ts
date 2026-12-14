import AxeBuilder from '@axe-core/playwright';
import { mkdirSync, readFileSync, rmSync, writeFileSync } from 'node:fs';
import { join } from 'node:path';

import { type Page, expect, test } from '@playwright/test';

import { BASE_URL, LIBRARY_ROOT, STORAGE_STATE } from './support/env';
import { minimalEpub, zipDeflated } from './support/zip';

/**
 * The "in archive" indicator on the book detail page (feature 005, US6;
 * FR-046, NFR-015, SC-011), in English and in German.
 *
 * Per locale, one library over its own folder holding a deflated ZIP with one
 * EPUB inside a sub-folder, and a loose EPUB beside it:
 *   - the zipped book's file row carries the "in <zip>" badge (text, plus an
 *     aria-hidden icon); the badge is reachable with Tab only, its title is the
 *     entry path and its accessible description names archive and entry path;
 *   - the loose book's file row has no badge.
 *
 * Everything is removed at the end: the library through the UI, the folder from
 * disk. Axe (WCAG 2 A/AA) runs on both detail pages.
 */
const LOCALES = join(__dirname, '..', 'src', 'app', 'core', 'i18n', 'locales');

type Catalog = Record<string, string>;
type Locale = 'en' | 'de';

function catalog(locale: Locale): Catalog {
  const out: Catalog = {};
  for (const name of ['app', 'admin', 'books', 'archives-form', 'archives-detail']) {
    Object.assign(out, JSON.parse(readFileSync(join(LOCALES, locale, `${name}.json`), 'utf8')));
  }
  return out;
}

const CATALOG: Record<Locale, Catalog> = { en: catalog('en'), de: catalog('de') };

function fill(text: string, values: Record<string, string | number>): string {
  return text.replace(/\{(\w+)\}/g, (_, key: string) => String(values[key]));
}

async function axe(page: Page) {
  const results = await new AxeBuilder({ page })
    .withTags(['wcag2a', 'wcag2aa', 'wcag21a', 'wcag21aa'])
    .analyze();
  return results.violations.filter((v) => v.impact === 'serious' || v.impact === 'critical');
}

/** Switches the UI language the way a person does: Account > Language. */
async function setLocale(page: Page, locale: Locale): Promise<void> {
  await page.goto('/account');
  await expect(page.getByTestId('language-section')).toBeVisible();
  await page.getByTestId('language-select').selectOption(locale);
  await expect(page.locator('html')).toHaveAttribute('lang', locale);
}

for (const locale of ['en', 'de'] as const) {
  const T = CATALOG[locale];
  const NAME = `Zip detail ${locale}`;
  const FOLDER = `archives-e2e/detail-${locale}`;
  const ZIP_NAME = `bundle-${locale}.zip`;
  const ENTRY = `shelf/Shelved Tale ${locale}.epub`;
  const ZIPPED = `Shelved Tale ${locale}`;
  const LOOSE = `Plain Tale ${locale}`;

  test.describe(`Book detail archive indicator (${locale})`, () => {
    test.describe.configure({ mode: 'serial' });

    test.beforeAll(() => {
      mkdirSync(join(LIBRARY_ROOT, FOLDER), { recursive: true });
      writeFileSync(
        join(LIBRARY_ROOT, FOLDER, `${LOOSE}.epub`),
        minimalEpub(LOOSE, 'Loose Author'),
      );
      writeFileSync(
        join(LIBRARY_ROOT, FOLDER, ZIP_NAME),
        zipDeflated([{ name: ENTRY, body: minimalEpub(ZIPPED, 'Archive Author') }]),
      );
    });

    test.afterAll(async ({ browser }) => {
      // A fresh context is English, whatever locale the tests used.
      const context = await browser.newContext({ baseURL: BASE_URL, storageState: STORAGE_STATE });
      const page = await context.newPage();
      try {
        await page.goto('/libraries');
        const link = page.getByRole('link', { name: NAME, exact: true });
        if ((await link.count()) > 0) {
          await link.click();
          await page
            .getByRole('button', { name: CATALOG.en['admin.libraries.form.delete'] })
            .click();
          await page
            .getByRole('button', {
              name: CATALOG.en['admin.libraries.form.delete.confirm'],
              exact: true,
            })
            .click();
          await expect(page).toHaveURL(/\/libraries$/);
        }
      } finally {
        await context.close();
        rmSync(join(LIBRARY_ROOT, FOLDER), { recursive: true, force: true });
      }
    });

    /** Polls the Books list until the titled book is there. */
    async function expectBook(page: Page, title: string): Promise<void> {
      await expect(async () => {
        await page.goto('/books');
        await expect(page.getByRole('heading', { level: 1 }).first()).toBeVisible();
        await expect(page.locator('.grid .title').filter({ hasText: title })).toHaveCount(1, {
          timeout: 3_000,
        });
      }).toPass({ timeout: 60_000, intervals: [1_000, 2_000, 3_000] });
    }

    async function openBook(page: Page, title: string): Promise<void> {
      await page.goto('/books');
      await page.locator('.grid .title').filter({ hasText: title }).click();
      await expect(page.getByRole('heading', { name: title, level: 1 })).toBeVisible();
    }

    test('creates the library and scans both books in', async ({ page }) => {
      test.setTimeout(120_000);
      await setLocale(page, locale);

      await page.goto('/libraries/new');
      await page.getByLabel(T['admin.libraries.form.name'], { exact: true }).fill(NAME);
      await page.locator('.path-row input').fill(FOLDER);
      await expect(page.getByRole('checkbox', { name: T['archives.form.toggle'] })).toBeChecked();
      await page.keyboard.press('Enter');
      await expect(page).toHaveURL(/\/libraries$/);

      const card = page
        .locator('li.card')
        .filter({ has: page.getByRole('heading', { name: NAME, level: 2 }) });
      await card.getByRole('button', { name: T['admin.libraries.scanNow'] }).click();

      await expectBook(page, ZIPPED);
      await expectBook(page, LOOSE);
    });

    test('the zipped book shows "in <zip>" on its file row, reachable by keyboard', async ({
      page,
    }) => {
      await setLocale(page, locale);
      await openBook(page, ZIPPED);

      const badge = page.getByTestId('archive-badge');
      await expect(badge).toHaveCount(1);
      // The badge sits on the file row of the one EPUB file.
      const row = page.locator('tr').filter({ has: badge });
      await expect(row).toContainText('EPUB');
      await expect(badge).toHaveText(fill(T['archives.detail.badge'], { archive: ZIP_NAME }));
      // Never colour alone: the icon is decorative, the text carries the meaning.
      await expect(badge.locator('svg')).toHaveAttribute('aria-hidden', 'true');

      // Keyboard-only: Tab from the top of the page reaches the badge.
      await page.locator('body').click({ position: { x: 1, y: 1 } });
      await page.evaluate(() => (document.activeElement as HTMLElement | null)?.blur());
      let reached = false;
      for (let i = 0; i < 60 && !reached; i++) {
        await page.keyboard.press('Tab');
        reached = await badge.evaluate((el) => el === document.activeElement);
      }
      expect(reached, 'Tab reaches the archive badge').toBe(true);
      await expect(badge).toBeFocused();

      // What a keyboard user gets on focus: the full entry path, as the title
      // and in the accessible description, which also names the archive.
      await expect(badge).toHaveAttribute('title', ENTRY);
      await expect(badge).toHaveAccessibleDescription(
        fill(T['archives.detail.description'], { archive: ZIP_NAME, path: ENTRY }),
      );
      expect(await axe(page), `axe (${locale}) on the zipped book`).toEqual([]);
    });

    test('a loose book shows no archive badge', async ({ page }) => {
      await setLocale(page, locale);
      await openBook(page, LOOSE);

      const row = page.locator('table:has(thead) tbody tr');
      await expect(row).toHaveCount(1);
      await expect(row).toContainText(`${LOOSE}.epub`);
      await expect(page.getByTestId('archive-badge')).toHaveCount(0);
      expect(await axe(page), `axe (${locale}) on the loose book`).toEqual([]);
    });
  });
}
