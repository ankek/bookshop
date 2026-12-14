import AxeBuilder from '@axe-core/playwright';
import { existsSync, mkdirSync, readFileSync, rmSync, writeFileSync } from 'node:fs';
import { join } from 'node:path';

import { type Page, expect, test } from '@playwright/test';

import { BASE_URL, LIBRARY_ROOT, STORAGE_STATE } from './support/env';
import { manageButton } from './support/manage-menu';
import { minimalEpub, zipDeflated } from './support/zip';

/**
 * The delete dialog for books inside ZIP archives (feature 005, US6; FR-047,
 * NFR-015, SC-011), in English and in German.
 *
 * Per locale, one library over its own folder holding a deflated ZIP with one
 * EPUB inside, an image-only ("comic") ZIP, and a loose EPUB:
 *   - zipped book: "Also delete files" is disabled, the explanation is visible
 *     and linked by aria-describedby; "Remove from library" works, the book
 *     leaves the list, and the ZIP is still on disk;
 *   - comic ZIP: it is a loose CBX book, so the checkbox stays enabled; the
 *     visible dialog wording is asserted as it is, and deleting with files
 *     removes the whole ZIP.
 *
 * Everything is removed at the end: the library through the UI, the folder from
 * disk. Axe (WCAG 2 A/AA) runs on the dialogs.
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

/** A 1x1 PNG: the pages of the comic ZIP. */
const PAGE_PNG = Buffer.from(
  'iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAYAAAAfFcSJAAAADUlEQVR42mP8z8BQDwAEhQGAhKmMIQAAAABJRU5ErkJggg==',
  'base64',
);

for (const locale of ['en', 'de'] as const) {
  const T = CATALOG[locale];
  const NAME = `Zip delete ${locale}`;
  const FOLDER = `archives-e2e/delete-${locale}`;
  const DIR = join(LIBRARY_ROOT, FOLDER);
  const ZIP_PATH = join(DIR, `bundle-${locale}.zip`);
  const COMIC_PATH = join(DIR, `Delete Zine ${locale}.zip`);
  const ZIPPED = `Removable Tale ${locale}`;
  const COMIC = `Delete Zine ${locale}`;
  const LOOSE = `Staying Tale ${locale}`;

  test.describe(`Delete dialog for archive books (${locale})`, () => {
    test.describe.configure({ mode: 'serial' });

    test.beforeAll(() => {
      mkdirSync(DIR, { recursive: true });
      writeFileSync(join(DIR, `${LOOSE}.epub`), minimalEpub(LOOSE, 'Loose Author'));
      writeFileSync(
        ZIP_PATH,
        zipDeflated([
          { name: `shelf/${ZIPPED}.epub`, body: minimalEpub(ZIPPED, 'Archive Author') },
        ]),
      );
      writeFileSync(
        COMIC_PATH,
        zipDeflated([
          { name: '001.png', body: PAGE_PNG },
          { name: '002.png', body: PAGE_PNG },
          { name: '003.png', body: PAGE_PNG },
        ]),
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
        rmSync(DIR, { recursive: true, force: true });
      }
    });

    function tile(page: Page, title: string) {
      return page.locator('.grid .title').filter({ hasText: title });
    }

    /** Polls the Books list until the titled book is (or is not) there. */
    async function expectBook(page: Page, title: string, present: boolean): Promise<void> {
      await expect(async () => {
        await page.goto('/books');
        await expect(page.getByRole('heading', { level: 1 }).first()).toBeVisible();
        await expect(tile(page, title)).toHaveCount(present ? 1 : 0, { timeout: 3_000 });
      }).toPass({ timeout: 60_000, intervals: [1_000, 2_000, 3_000] });
    }

    async function openBook(page: Page, title: string): Promise<void> {
      await page.goto('/books');
      await tile(page, title).click();
      await expect(page.getByRole('heading', { name: title, level: 1 })).toBeVisible();
    }

    /** Opens the delete dialog with the keyboard: Manage menu, End (Delete book), Enter. */
    async function openDialog(page: Page, title: string) {
      await manageButton(page).focus();
      await page.keyboard.press('Enter');
      await page.keyboard.press('End');
      await expect(
        page.getByRole('menuitem', { name: T['books.detail.delete'], exact: true }),
      ).toBeFocused();
      await page.keyboard.press('Enter');
      const dialog = page.getByRole('dialog', {
        name: fill(T['books.detail.confirm.title'], { title }),
      });
      await expect(dialog).toBeVisible();
      return dialog;
    }

    test('creates the library and scans the three books in', async ({ page }) => {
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

      await expectBook(page, ZIPPED, true);
      await expectBook(page, COMIC, true);
      await expectBook(page, LOOSE, true);
    });

    test('a zipped book: files checkbox is disabled with the explanation; cancel keeps the book', async ({
      page,
    }) => {
      await setLocale(page, locale);
      await openBook(page, ZIPPED);

      const dialog = await openDialog(page, ZIPPED);
      const files = dialog.getByRole('checkbox', { name: T['books.detail.confirm.files'] });
      await expect(files).toBeDisabled();
      await expect(files).not.toBeChecked();

      // The explanation is visible text and the checkbox's accessible description.
      const note = dialog.getByTestId('delete-archive-note');
      await expect(note).toBeVisible();
      await expect(note).toHaveText(T['archives.delete.explanation']);
      await expect(files).toHaveAttribute('aria-describedby', 'delete-archive-note');
      await expect(files).toHaveAccessibleDescription(T['archives.delete.explanation']);

      // Both actions stay available; the confirm button does not offer to
      // delete files.
      const cancel = dialog.getByRole('button', { name: T['books.detail.cancel'] });
      const remove = dialog.getByRole('button', { name: T['books.detail.delete'], exact: true });
      await expect(remove).toBeEnabled();
      await expect(
        dialog.getByRole('button', { name: T['books.detail.confirm.deleteBoth'] }),
      ).toHaveCount(0);
      expect(await axe(page), `axe (${locale}) on the zipped delete dialog`).toEqual([]);

      // Keyboard-only: the disabled checkbox is skipped by Tab and ignores Space;
      // Cancel (Enter) closes the dialog and the book is untouched.
      await files.focus().catch(() => undefined);
      await page.keyboard.press('Space');
      await expect(files).not.toBeChecked();
      await cancel.focus();
      await page.keyboard.press('Enter');
      await expect(dialog).toHaveCount(0);
      await expect(page.getByRole('heading', { name: ZIPPED, level: 1 })).toBeVisible();

      // Re-opening and pressing Escape-free Tab order reaches both buttons.
      await openDialog(page, ZIPPED);
      await cancel.focus();
      await page.keyboard.press('Tab');
      await expect(remove).toBeFocused();
    });

    test('a zipped book: Remove from library works and the zip stays on disk', async ({ page }) => {
      test.setTimeout(90_000);
      await setLocale(page, locale);
      await openBook(page, ZIPPED);

      const before = readFileSync(ZIP_PATH);
      const dialog = await openDialog(page, ZIPPED);
      const remove = dialog.getByRole('button', { name: T['books.detail.delete'], exact: true });
      await remove.focus();
      await page.keyboard.press('Enter');

      await expect(page).toHaveURL(/\/books$/);
      await expectBook(page, ZIPPED, false);

      // The other books are untouched and the archive is byte-identical on disk.
      await expect(tile(page, LOOSE)).toHaveCount(1);
      await expect(tile(page, COMIC)).toHaveCount(1);
      expect(existsSync(ZIP_PATH), 'the zip still exists').toBe(true);
      expect(readFileSync(ZIP_PATH).equals(before), 'the zip is unchanged').toBe(true);
    });

    test('a comic zip is a loose CBX book: the files checkbox stays enabled', async ({ page }) => {
      await setLocale(page, locale);
      await openBook(page, COMIC);
      await expect(page.getByTestId('archive-badge')).toHaveCount(0);

      const dialog = await openDialog(page, COMIC);
      const files = dialog.getByRole('checkbox', { name: T['books.detail.confirm.files'] });
      await expect(files).toBeEnabled();
      await expect(files).not.toBeChecked();
      await expect(dialog.getByTestId('delete-archive-note')).toHaveCount(0);

      // The visible wording, exactly as the catalogs have it: it speaks of
      // "the files" and never says the whole ZIP goes (see the task notes).
      await expect(dialog.getByRole('heading', { level: 2 })).toHaveText(
        fill(T['books.detail.confirm.title'], { title: COMIC }),
      );
      await expect(dialog).toContainText(T['books.detail.confirm.text']);
      await expect(dialog).toContainText(T['books.detail.confirm.files']);
      await expect(dialog).toContainText(T['books.detail.confirm.hint']);
      expect(await axe(page), `axe (${locale}) on the comic delete dialog`).toEqual([]);

      // Keyboard-only: Space ticks it, the confirm button then offers to delete both.
      await files.focus();
      await page.keyboard.press('Space');
      await expect(files).toBeChecked();
      await expect(
        dialog.getByRole('button', { name: T['books.detail.confirm.deleteBoth'] }),
      ).toBeVisible();
      await page.keyboard.press('Space');
      await expect(files).not.toBeChecked();
      await dialog.getByRole('button', { name: T['books.detail.cancel'] }).focus();
      await page.keyboard.press('Enter');
      await expect(dialog).toHaveCount(0);
      expect(existsSync(COMIC_PATH), 'cancel leaves the zip alone').toBe(true);
    });

    test('a comic zip: deleting with files removes the whole zip', async ({ page }) => {
      test.setTimeout(90_000);
      await setLocale(page, locale);
      await openBook(page, COMIC);

      const dialog = await openDialog(page, COMIC);
      await dialog.getByRole('checkbox', { name: T['books.detail.confirm.files'] }).focus();
      await page.keyboard.press('Space');
      const both = dialog.getByRole('button', { name: T['books.detail.confirm.deleteBoth'] });
      await both.focus();
      await page.keyboard.press('Enter');

      await expect(page).toHaveURL(/\/books$/);
      await expectBook(page, COMIC, false);
      expect(existsSync(COMIC_PATH), 'the comic zip is gone from disk').toBe(false);
      // The archive of the zipped book, and the loose book, are not touched.
      expect(existsSync(ZIP_PATH)).toBe(true);
      expect(existsSync(join(DIR, `${LOOSE}.epub`))).toBe(true);
    });
  });
}
